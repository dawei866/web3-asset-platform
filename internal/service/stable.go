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

// StableSettleService handles the stablecoin settlement domain (no minting/issuance; platform-side settlement/transfers/reconciliation only)
type StableSettleService struct {
	db       *gorm.DB
	ledger   *LedgerService
	gw       *gateway.Gateway
	wo       *WorkOrderService
	chainID  int64
	decimals int32
}

// NewStableSettleService constructs the service
func NewStableSettleService(db *gorm.DB, ledger *LedgerService, gw *gateway.Gateway, wo *WorkOrderService,
	chainID int64, decimals int32) *StableSettleService {
	return &StableSettleService{db: db, ledger: ledger, gw: gw, wo: wo, chainID: chainID, decimals: decimals}
}

// ToRawAmount converts a business amount to the on-chain smallest unit
func (s *StableSettleService) ToRawAmount(amount decimal.Decimal) *big.Int {
	return amount.Mul(decimal.New(1, s.decimals)).BigInt()
}

// SpecialAccountID returns the account ID of the stablecoin settlement special account
func (s *StableSettleService) SpecialAccountID() (int64, error) {
	var acc model.Account
	err := s.db.Where("account_type = ?", model.AccountTypeStableSpecial).First(&acc).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, e.New(e.CodeInternal, "stablecoin settlement special account not found, check seed data")
	}
	return acc.ID, err
}

// CreateForRedeem creates a settlement order triggered by the RWA redemption flow (biz_type=RWA_REDEEM)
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

// Audit approves or rejects a settlement order: on approval it freezes the special account funds and broadcasts the transfer
func (s *StableSettleService) Audit(settleID, operatorID int64, pass bool) error {
	var order model.StablecoinSettleOrder
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&order, "id = ?", settleID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return e.New(e.CodeNotFound, "settlement order not found")
			}
			return err
		}
		if order.Status != model.SettleWaitAudit {
			return e.New(e.CodeStatusInvalid, "settlement order is not in the audit stage: "+order.Status)
		}
		if !pass {
			return tx.Model(&model.StablecoinSettleOrder{}).Where("id = ?", settleID).
				Updates(map[string]interface{}{"status": model.SettleChainFail, "update_time": gorm.Expr("now()")}).Error
		}
		specialID, err := s.SpecialAccountID()
		if err != nil {
			return err
		}
		// Pre-settlement freeze: lock special account funds
		if err := s.ledger.Freeze(tx, FlowParam{
			AccountID:   specialID,
			AssetSymbol: order.AssetSymbol,
			Amount:      order.Amount,
			FlowType:    model.FlowTypeFreeze,
			BizType:     "SETTLE_ORDER",
			BizID:       order.ID,
			Remark:      "Freeze for settlement transfer " + order.SettleNo,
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
	// Broadcast the stablecoin transfer (special account → receiver address)
	_, serr := s.gw.SubmitStableTransfer(order.ID, order.ReceiverAddress, s.ToRawAmount(order.Amount))
	return serr
}

// OnTxStatus handles on-chain transaction status callbacks:
//
//	CONFIRMED → debit the frozen funds from the special account, settlement succeeded
//	FAILED    → unfreeze, settlement failed
//	PENDING_TIMEOUT → work order alert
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
			Description: fmt.Sprintf("Stablecoin settlement order #%d transfer has been pending for too long, manual review required", settleID),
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
			Remark:      "Stablecoin settlement payout " + order.SettleNo,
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
		// Transfer failed: unfreeze the special account funds
		if err := s.ledger.Unfreeze(tx, FlowParam{
			AccountID:   specialID,
			AssetSymbol: order.AssetSymbol,
			Amount:      order.Amount,
			FlowType:    model.FlowTypeUnfreeze,
			BizType:     "SETTLE_ORDER",
			BizID:       order.ID,
			Remark:      "Unfreeze after failed settlement transfer " + order.SettleNo,
		}); err != nil {
			return err
		}
		return tx.Model(&model.StablecoinSettleOrder{}).Where("id = ?", settleID).
			Updates(map[string]interface{}{"status": model.SettleChainFail, "update_time": gorm.Expr("now()")}).Error
	})
}

// List returns settlement orders with pagination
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

// Get returns settlement order details
func (s *StableSettleService) Get(id int64) (*model.StablecoinSettleOrder, error) {
	var o model.StablecoinSettleOrder
	err := s.db.First(&o, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, e.New(e.CodeNotFound, "settlement order not found")
	}
	return &o, err
}
