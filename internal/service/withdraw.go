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

// WithdrawService CEX提现业务（主动提现：审批流 → 广播上链 → 结果追踪）
type WithdrawService struct {
	db        *gorm.DB
	ledger    *LedgerService
	risk      *RiskService
	wo        *WorkOrderService
	gw        *gateway.Gateway
	chainID   int64
	decimals  int32
}

// NewWithdrawService 构造
func NewWithdrawService(db *gorm.DB, ledger *LedgerService, risk *RiskService, wo *WorkOrderService,
	gw *gateway.Gateway, chainID int64, decimals int32) *WithdrawService {
	return &WithdrawService{db: db, ledger: ledger, risk: risk, wo: wo, gw: gw, chainID: chainID, decimals: decimals}
}

// ToRawAmount 业务金额(小数) → 链上最小单位整数
func (s *WithdrawService) ToRawAmount(amount decimal.Decimal) *big.Int {
	mul := decimal.New(1, s.decimals)
	return amount.Mul(mul).BigInt()
}

// Apply 创建提现申请：校验余额/黑名单/限额 → 冻结预扣 → 生成单据
func (s *WithdrawService) Apply(accountID int64, assetSymbol string, amount decimal.Decimal, targetAddress string) (*model.WithdrawOrder, error) {
	if !u.ValidAddress(targetAddress) {
		return nil, e.New(e.CodeParamError, "提现目标地址格式不合法")
	}
	if assetSymbol != model.AssetUSDC {
		return nil, e.New(e.CodeParamError, "仅支持 USDC 提现（当前版本）")
	}
	// 风控：目标地址风险标签检查（BLACK硬拦截；FREEZE/WATCH预警并强制人工审核）
	tag, hit := s.risk.CheckAddress(s.chainID, targetAddress)
	if hit && tag == model.RiskTagBlack {
		return nil, e.New(e.CodeRiskRejected, "提现目标地址在黑名单中，已拦截")
	}
	// 限额风控：超过阈值需人工审核
	needManual, reason, err := s.risk.WithdrawLimitCheck(accountID, assetSymbol, amount)
	if err != nil {
		return nil, err
	}
	// 风险标签预警（FREEZE冻结预警/WATCH观察预警）：生成风控工单并强制人工审核
	if hit {
		_, _ = s.wo.Create(0, CreateParam{
			WorkType:    model.WorkTypeRiskAlert,
			BizType:     "WITHDRAW_ORDER",
			BizID:       0,
			Description: fmt.Sprintf("提现风险预警: 目标地址 %s 命中[%s]标签，已强制转人工风控审核 target=%s", targetAddress, tag, targetAddress),
		})
		needManual = true
		reason = "目标地址命中风险标签[" + tag + "]，强制人工审核"
	}

	var order model.WithdrawOrder
	err = s.db.Transaction(func(tx *gorm.DB) error {
		order = model.WithdrawOrder{
			OrderNo:       u.GenOrderNo(u.PrefixWithdraw),
			ChainID:       s.chainID,
			AccountID:     accountID,
			AssetSymbol:   assetSymbol,
			Amount:        amount,
			TargetAddress: u.NormalizeAddress(targetAddress),
			OrderStatus:   model.WithdrawDraft,
		}
		if err := tx.Create(&order).Error; err != nil {
			return err
		}
		// 资金锁：行锁余额并冻结预扣（防止并发超提）
		remark := "提现预扣冻结"
		if needManual {
			remark = "提现预扣冻结(" + reason + ")"
		}
		if err := s.ledger.Freeze(tx, FlowParam{
			AccountID:   accountID,
			AssetSymbol: assetSymbol,
			Amount:      amount,
			FlowType:    model.FlowTypeFreeze,
			BizType:     "WITHDRAW_ORDER",
			BizID:       order.ID,
			Remark:      remark,
		}); err != nil {
			return err
		}
		// 状态流转：小额自动过风控初审，大额转人工风控
		next := model.WithdrawAccountAudit
		if needManual {
			next = model.WithdrawRiskAudit
		}
		if err := tx.Model(&model.WithdrawOrder{}).Where("id = ?", order.ID).
			Updates(map[string]interface{}{"order_status": next, "update_time": gorm.Expr("now()")}).Error; err != nil {
			return err
		}
		order.OrderStatus = next
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &order, nil
}

// RiskAudit 风控初审：RISK_AUDIT → ACCOUNT_AUDIT / FAILED
func (s *WithdrawService) RiskAudit(orderID, operatorID int64, pass bool, remark string) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		var order model.WithdrawOrder
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&order, "id = ?", orderID).Error; err != nil {
			return err
		}
		if order.OrderStatus != model.WithdrawRiskAudit {
			return e.New(e.CodeStatusInvalid, "提现单状态不在风控审核环节: "+order.OrderStatus)
		}
		if pass {
			return tx.Model(&model.WithdrawOrder{}).Where("id = ?", orderID).
				Updates(map[string]interface{}{
					"order_status":        model.WithdrawAccountAudit,
					"risk_audit_operator": operatorID,
					"update_time":         gorm.Expr("now()"),
				}).Error
		}
		// 拒绝：解冻 + 置失败
		if err := s.unfreezeOrder(tx, &order, "风控拒绝: "+remark); err != nil {
			return err
		}
		return tx.Model(&model.WithdrawOrder{}).Where("id = ?", orderID).
			Updates(map[string]interface{}{
				"order_status":        model.WithdrawFailed,
				"risk_audit_operator": operatorID,
				"fail_reason":         "风控拒绝: " + remark,
				"update_time":         gorm.Expr("now()"),
			}).Error
	})
}

// FundAudit 会计复核：ACCOUNT_AUDIT → BROADCASTING（广播上链）
func (s *WithdrawService) FundAudit(orderID, operatorID int64, pass bool, remark string) error {
	var order model.WithdrawOrder
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&order, "id = ?", orderID).Error; err != nil {
			return err
		}
		if order.OrderStatus != model.WithdrawAccountAudit {
			return e.New(e.CodeStatusInvalid, "提现单状态不在会计复核环节: "+order.OrderStatus)
		}
		if !pass {
			if err := s.unfreezeOrder(tx, &order, "会计复核拒绝: "+remark); err != nil {
				return err
			}
			return tx.Model(&model.WithdrawOrder{}).Where("id = ?", orderID).
				Updates(map[string]interface{}{
					"order_status":        model.WithdrawFailed,
					"fund_audit_operator": operatorID,
					"fail_reason":         "会计复核拒绝: " + remark,
					"update_time":         gorm.Expr("now()"),
				}).Error
		}
		// 复核通过：先在事务内标记广播中
		return tx.Model(&model.WithdrawOrder{}).Where("id = ?", orderID).
			Updates(map[string]interface{}{
				"order_status":        model.WithdrawBroadcasting,
				"fund_audit_operator": operatorID,
				"update_time":         gorm.Expr("now()"),
			}).Error
	})
	if err != nil {
		return err
	}
	// 事务外广播上链（避免RPC在DB事务内）；失败由回调统一处理
	_, serr := s.gw.SubmitWithdraw(order.ID, order.TargetAddress, s.ToRawAmount(order.Amount))
	return serr
}

// OnTxStatus 链交易状态回调（交易网关注册）
//   CONFIRMED       → 扣减冻结余额，单据成功
//   FAILED          → 自动解冻，单据失败，生成失败工单
//   PENDING_TIMEOUT → 单据超时，资金保持冻结，生成工单人工决策
func (s *WithdrawService) OnTxStatus(orderID int64, status, errMsg string) {
	switch status {
	case model.TxStatusConfirmed:
		_ = s.onConfirmed(orderID)
	case model.TxStatusFailed:
		_ = s.onFailed(orderID, errMsg)
	case model.TxStatusPendingTimeout:
		_ = s.onTimeout(orderID)
	}
}

func (s *WithdrawService) onConfirmed(orderID int64) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		var order model.WithdrawOrder
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&order, "id = ?", orderID).Error; err != nil {
			return err
		}
		if order.OrderStatus != model.WithdrawBroadcasting {
			return nil // 并发保护
		}
		// 正式扣减：frozen -= amount 且 total -= amount
		if err := s.ledger.DebitFrozen(tx, FlowParam{
			AccountID:   order.AccountID,
			AssetSymbol: order.AssetSymbol,
			Amount:      order.Amount,
			FlowType:    model.FlowTypeWithdraw,
			BizType:     "WITHDRAW_ORDER",
			BizID:       order.ID,
			Remark:      "提现成功扣款 " + order.OrderNo,
		}); err != nil {
			return err
		}
		return tx.Model(&model.WithdrawOrder{}).Where("id = ?", orderID).
			Updates(map[string]interface{}{"order_status": model.WithdrawSuccess, "update_time": gorm.Expr("now()")}).Error
	})
}

func (s *WithdrawService) onFailed(orderID int64, errMsg string) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		var order model.WithdrawOrder
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&order, "id = ?", orderID).Error; err != nil {
			return err
		}
		if order.OrderStatus != model.WithdrawBroadcasting && order.OrderStatus != model.WithdrawPendingTimeout {
			return nil
		}
		// 链交易失败：自动解冻用户余额（异常场景7）
		if err := s.unfreezeOrder(tx, &order, "链交易失败"); err != nil {
			return err
		}
		return tx.Model(&model.WithdrawOrder{}).Where("id = ?", orderID).
			Updates(map[string]interface{}{
				"order_status": model.WithdrawFailed,
				"fail_reason":  errMsg,
				"update_time":  gorm.Expr("now()"),
			}).Error
	})
}

func (s *WithdrawService) onTimeout(orderID int64) error {
	err := s.db.Transaction(func(tx *gorm.DB) error {
		var order model.WithdrawOrder
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&order, "id = ?", orderID).Error; err != nil {
			return err
		}
		if order.OrderStatus != model.WithdrawBroadcasting {
			return nil
		}
		return tx.Model(&model.WithdrawOrder{}).Where("id = ?", orderID).
			Updates(map[string]interface{}{
				"order_status": model.WithdrawPendingTimeout,
				"fail_reason":  "交易长时间Pending未打包，资金保持冻结，等待人工决策",
				"update_time":  gorm.Expr("now()"),
			}).Error
	})
	if err == nil {
		_, _ = s.wo.Create(0, CreateParam{
			WorkType:    model.WorkTypeWithdrawFail,
			BizType:     "WITHDRAW_ORDER",
			BizID:       orderID,
			Description: fmt.Sprintf("提现单#%d 交易长时间Pending超时，请人工决策重发或撤销（余额保持冻结）", orderID),
		})
	}
	return err
}

// Cancel 超时提现人工撤销：解冻 + 置失败
func (s *WithdrawService) Cancel(orderID, operatorID int64) error {
	err := s.db.Transaction(func(tx *gorm.DB) error {
		var order model.WithdrawOrder
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&order, "id = ?", orderID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return e.New(e.CodeNotFound, "提现单不存在")
			}
			return err
		}
		if order.OrderStatus != model.WithdrawPendingTimeout && order.OrderStatus != model.WithdrawBroadcasting {
			return e.New(e.CodeStatusInvalid, "仅超时/广播中的提现单允许撤销: "+order.OrderStatus)
		}
		if err := s.unfreezeOrder(tx, &order, "人工撤销"); err != nil {
			return err
		}
		return tx.Model(&model.WithdrawOrder{}).Where("id = ?", orderID).
			Updates(map[string]interface{}{
				"order_status": model.WithdrawFailed,
				"fail_reason":  "人工撤销(操作人#" + fmt.Sprintf("%d", operatorID) + ")",
				"update_time":  gorm.Expr("now()"),
			}).Error
	})
	return err
}

// Rebroadcast 超时提现人工重发
func (s *WithdrawService) Rebroadcast(orderID int64) error {
	var order model.WithdrawOrder
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&order, "id = ?", orderID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return e.New(e.CodeNotFound, "提现单不存在")
			}
			return err
		}
		if order.OrderStatus != model.WithdrawPendingTimeout {
			return e.New(e.CodeStatusInvalid, "仅超时提现单允许重发: "+order.OrderStatus)
		}
		return tx.Model(&model.WithdrawOrder{}).Where("id = ?", orderID).
			Updates(map[string]interface{}{
				"order_status": model.WithdrawBroadcasting,
				"update_time":  gorm.Expr("now()"),
			}).Error
	})
	if err != nil {
		return err
	}
	_, serr := s.gw.SubmitWithdraw(order.ID, order.TargetAddress, s.ToRawAmount(order.Amount))
	return serr
}

// unfreezeOrder 解冻提现冻结资金（事务内）
func (s *WithdrawService) unfreezeOrder(tx *gorm.DB, order *model.WithdrawOrder, reason string) error {
	return s.ledger.Unfreeze(tx, FlowParam{
		AccountID:   order.AccountID,
		AssetSymbol: order.AssetSymbol,
		Amount:      order.Amount,
		FlowType:    model.FlowTypeUnfreeze,
		BizType:     "WITHDRAW_ORDER",
		BizID:       order.ID,
		Remark:      "提现解冻 " + order.OrderNo + " 原因:" + reason,
	})
}

// List 提现单分页
func (s *WithdrawService) List(status string, pageNum, pageSize int) (int64, []model.WithdrawOrder, error) {
	q := s.db.Model(&model.WithdrawOrder{})
	if status != "" {
		q = q.Where("order_status = ?", status)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return 0, nil, err
	}
	var list []model.WithdrawOrder
	err := q.Order("id DESC").Offset((pageNum - 1) * pageSize).Limit(pageSize).Find(&list).Error
	return total, list, err
}

// Get 提现单详情
func (s *WithdrawService) Get(id int64) (*model.WithdrawOrder, error) {
	var o model.WithdrawOrder
	err := s.db.First(&o, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, e.New(e.CodeNotFound, "提现单不存在")
	}
	return &o, err
}
