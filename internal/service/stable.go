package service

import (
	"errors"
	"fmt"
	"math/big"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"web3-asset-platform/internal/gateway"
	"web3-asset-platform/internal/model"
	"web3-asset-platform/internal/pkg/e"
	"web3-asset-platform/internal/pkg/u"
)

// StableSettleService 稳定币结算对账域（不做铸造发行，仅平台侧结算/转账/对账）
type StableSettleService struct {
	db       *gorm.DB
	ledger   *LedgerService
	gw       *gateway.Gateway
	wo       *WorkOrderService
	chainID  int64
	decimals int32
}

// NewStableSettleService 构造
func NewStableSettleService(db *gorm.DB, ledger *LedgerService, gw *gateway.Gateway, wo *WorkOrderService,
	chainID int64, decimals int32) *StableSettleService {
	return &StableSettleService{db: db, ledger: ledger, gw: gw, wo: wo, chainID: chainID, decimals: decimals}
}

// ToRawAmount 业务金额 → 链上最小单位
func (s *StableSettleService) ToRawAmount(amount decimal.Decimal) *big.Int {
	return amount.Mul(decimal.New(1, s.decimals)).BigInt()
}

// SpecialAccountID 获取稳定币结算专户账户ID
func (s *StableSettleService) SpecialAccountID() (int64, error) {
	var acc model.Account
	err := s.db.Where("account_type = ?", model.AccountTypeStableSpecial).First(&acc).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, e.New(e.CodeInternal, "稳定币结算专户不存在，请检查种子数据")
	}
	return acc.ID, err
}

// CreateForRedeem 由RWA赎回业务触发生成结算申请单（biz_type=RWA_REDEEM）
func (s *StableSettleService) CreateForRedeem(redeemID int64, receiver string, amount decimal.Decimal) (*model.StablecoinSettleOrder, error) {
	order := model.StablecoinSettleOrder{
		SettleNo:        u.GenOrderNo(u.PrefixSettle),
		BizType:         "RWA_REDEEM",
		BizID:           redeemID,
		ChainID:         s.chainID,
		AssetSymbol:     model.AssetUSDC,
		Amount:          amount,
		ReceiverAddress: u.NormalizeAddress(receiver),
		Status:          model.SettleWaitAudit,
	}
	if err := s.db.Create(&order).Error; err != nil {
		return nil, err
	}
	return &order, nil
}

// Audit 结算单审批：通过则冻结专户资金并广播转账
func (s *StableSettleService) Audit(settleID, operatorID int64, pass bool) error {
	var order model.StablecoinSettleOrder
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&order, "id = ?", settleID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return e.New(e.CodeNotFound, "结算单不存在")
			}
			return err
		}
		if order.Status != model.SettleWaitAudit {
			return e.New(e.CodeStatusInvalid, "结算单状态不在审批环节: "+order.Status)
		}
		if !pass {
			return tx.Model(&model.StablecoinSettleOrder{}).Where("id = ?", settleID).
				Updates(map[string]interface{}{"status": model.SettleChainFail, "update_time": gorm.Expr("now()")}).Error
		}
		specialID, err := s.SpecialAccountID()
		if err != nil {
			return err
		}
		// 结算预扣冻结：专户资金锁定
		if err := s.ledger.Freeze(tx, FlowParam{
			AccountID:   specialID,
			AssetSymbol: order.AssetSymbol,
			Amount:      order.Amount,
			FlowType:    model.FlowTypeFreeze,
			BizType:     "SETTLE_ORDER",
			BizID:       order.ID,
			Remark:      "结算转账冻结 " + order.SettleNo,
		}); err != nil {
			return err
		}
		return tx.Model(&model.StablecoinSettleOrder{}).Where("id = ?", settleID).
			Updates(map[string]interface{}{"status": model.SettleAuditPass, "audit_operator": operatorID, "update_time": gorm.Expr("now()")}).Error
	})
	if err != nil {
		return err
	}
	if !pass {
		return nil
	}
	// 广播稳定币转账（专户 → 收款地址）
	_, serr := s.gw.SubmitStableTransfer(order.ID, order.ReceiverAddress, s.ToRawAmount(order.Amount))
	return serr
}

// OnTxStatus 链交易状态回调：
//   CONFIRMED → 专户扣减冻结，结算成功
//   FAILED    → 解冻，结算失败
//   PENDING_TIMEOUT → 工单告警
func (s *StableSettleService) OnTxStatus(settleID int64, status, errMsg string) {
	switch status {
	case model.TxStatusConfirmed:
		_ = s.onConfirmed(settleID)
	case model.TxStatusFailed:
		_ = s.onFailed(settleID, errMsg)
	case model.TxStatusPendingTimeout:
		_, _ = s.wo.Create(0, CreateParam{
			WorkType:    model.WorkTypeFundDiff,
			BizType:     "SETTLE_ORDER",
			BizID:       settleID,
			Description: fmt.Sprintf("稳定币结算单#%d 转账长时间Pending，请人工核查", settleID),
		})
	}
}

func (s *StableSettleService) onConfirmed(settleID int64) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		var order model.StablecoinSettleOrder
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&order, "id = ?", settleID).Error; err != nil {
			return err
		}
		if order.Status != model.SettleAuditPass {
			return nil
		}
		specialID, err := s.SpecialAccountID()
		if err != nil {
			return err
		}
		if err := s.ledger.DebitFrozen(tx, FlowParam{
			AccountID:   specialID,
			AssetSymbol: order.AssetSymbol,
			Amount:      order.Amount,
			FlowType:    model.FlowTypeSettlePay,
			BizType:     "SETTLE_ORDER",
			BizID:       order.ID,
			Remark:      "稳定币结算支出 " + order.SettleNo,
		}); err != nil {
			return err
		}
		return tx.Model(&model.StablecoinSettleOrder{}).Where("id = ?", settleID).
			Updates(map[string]interface{}{"status": model.SettleChainSuccess, "update_time": gorm.Expr("now()")}).Error
	})
}

func (s *StableSettleService) onFailed(settleID int64, errMsg string) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		var order model.StablecoinSettleOrder
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&order, "id = ?", settleID).Error; err != nil {
			return err
		}
		if order.Status != model.SettleAuditPass {
			return nil
		}
		specialID, err := s.SpecialAccountID()
		if err != nil {
			return err
		}
		// 转账失败：解冻专户资金
		if err := s.ledger.Unfreeze(tx, FlowParam{
			AccountID:   specialID,
			AssetSymbol: order.AssetSymbol,
			Amount:      order.Amount,
			FlowType:    model.FlowTypeUnfreeze,
			BizType:     "SETTLE_ORDER",
			BizID:       order.ID,
			Remark:      "结算转账失败解冻 " + order.SettleNo,
		}); err != nil {
			return err
		}
		return tx.Model(&model.StablecoinSettleOrder{}).Where("id = ?", settleID).
			Updates(map[string]interface{}{"status": model.SettleChainFail, "update_time": gorm.Expr("now()")}).Error
	})
}

// List 结算单分页
func (s *StableSettleService) List(status string, pageNum, pageSize int) (int64, []model.StablecoinSettleOrder, error) {
	q := s.db.Model(&model.StablecoinSettleOrder{})
	if status != "" {
		q = q.Where("status = ?", status)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return 0, nil, err
	}
	var list []model.StablecoinSettleOrder
	err := q.Order("id DESC").Offset((pageNum - 1) * pageSize).Limit(pageSize).Find(&list).Error
	return total, list, err
}

// Get 结算单详情
func (s *StableSettleService) Get(id int64) (*model.StablecoinSettleOrder, error) {
	var o model.StablecoinSettleOrder
	err := s.db.First(&o, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, e.New(e.CodeNotFound, "结算单不存在")
	}
	return &o, err
}
