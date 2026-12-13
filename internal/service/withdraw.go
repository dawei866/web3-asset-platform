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

// WithdrawService handles CEX withdrawal business (active withdrawals: approval flow → broadcast on-chain → result tracking)
type WithdrawService struct {
	db       *gorm.DB
	ledger   *LedgerService
	risk     *RiskService
	wo       *WorkOrderService
	gw       *gateway.Gateway
	chainID  int64
	decimals int32
}

// NewWithdrawService constructs the service.
func NewWithdrawService(db *gorm.DB, ledger *LedgerService, risk *RiskService, wo *WorkOrderService,
	gw *gateway.Gateway, chainID int64, decimals int32) *WithdrawService {
	return &WithdrawService{db: db, ledger: ledger, risk: risk, wo: wo, gw: gw, chainID: chainID, decimals: decimals}
}

// ToRawAmount converts a business amount (decimal) to the integer smallest on-chain unit
func (s *WithdrawService) ToRawAmount(amount decimal.Decimal) *big.Int {
	mul := decimal.New(1, s.decimals)
	return amount.Mul(mul).BigInt()
}

// Apply creates a withdrawal request: validates balance/blacklist/limits → freezes funds upfront → creates the document
func (s *WithdrawService) Apply(accountID int64, assetSymbol string, amount decimal.Decimal, targetAddress string) (*model.WithdrawOrder, error) {
	if !u.ValidAddress(targetAddress) {
		return nil, e.New(e.CodeParamError, "Invalid withdrawal target address format")
	}
	if assetSymbol != model.AssetUSDC {
		return nil, e.New(e.CodeParamError, "Only USDC withdrawals are supported (current version)")
	}
	// risk control: target address risk-tag check (BLACK hard-blocks; FREEZE/WATCH alert and force manual review)
	tag, hit := s.risk.CheckAddress(s.chainID, targetAddress)
	if hit && tag == model.RiskTagBlack {
		return nil, e.New(e.CodeRiskRejected, "Withdrawal target address is blacklisted, blocked")
	}
	// limit risk control: amounts above the threshold require manual review
	needManual, reason, err := s.risk.WithdrawLimitCheck(accountID, assetSymbol, amount)
	if err != nil {
		return nil, err
	}
	// risk-tag alerts (FREEZE freeze alert / WATCH observation alert): create a risk work order and force manual review
	if hit {
		_, _ = s.wo.Create(0, CreateParam{
			WorkType:    model.WorkTypeRiskAlert,
			BizType:     "WITHDRAW_ORDER",
			BizID:       0,
			Description: fmt.Sprintf("Withdrawal risk alert: target address %s hit tag [%s], forced to manual risk review target=%s", targetAddress, tag, targetAddress),
		})
		needManual = true
		reason = "target address hit risk tag [" + tag + "], forced manual review"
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
		// fund lock: row-lock the balance and freeze upfront (prevents concurrent over-withdrawal)
		remark := "withdrawal upfront freeze"
		if needManual {
			remark = "withdrawal upfront freeze (" + reason + ")"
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
		// status transition: small amounts auto-pass risk review, large amounts go to manual risk control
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

// RiskAudit performs the risk-control first review: RISK_AUDIT → ACCOUNT_AUDIT / FAILED
func (s *WithdrawService) RiskAudit(orderID, operatorID int64, pass bool, remark string) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		var order model.WithdrawOrder
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&order, "id = ?", orderID).Error; err != nil {
			return err
		}
		if order.OrderStatus != model.WithdrawRiskAudit {
			return e.New(e.CodeStatusInvalid, "Withdrawal order is not in the risk-review stage: "+order.OrderStatus)
		}
		if pass {
			return tx.Model(&model.WithdrawOrder{}).Where("id = ?", orderID).
				Updates(map[string]interface{}{
					"order_status":        model.WithdrawAccountAudit,
					"risk_audit_operator": operatorID,
					"update_time":         gorm.Expr("now()"),
				}).Error
		}
		// rejected: unfreeze + mark failed
		if err := s.unfreezeOrder(tx, &order, "risk control rejected: "+remark); err != nil {
			return err
		}
		return tx.Model(&model.WithdrawOrder{}).Where("id = ?", orderID).
			Updates(map[string]interface{}{
				"order_status":        model.WithdrawFailed,
				"risk_audit_operator": operatorID,
				"fail_reason":         "risk control rejected: " + remark,
				"update_time":         gorm.Expr("now()"),
			}).Error
	})
}

// FundAudit performs the accountant review: ACCOUNT_AUDIT → BROADCASTING (broadcast on-chain)
func (s *WithdrawService) FundAudit(orderID, operatorID int64, pass bool, remark string) error {
	var order model.WithdrawOrder
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&order, "id = ?", orderID).Error; err != nil {
			return err
		}
		if order.OrderStatus != model.WithdrawAccountAudit {
			return e.New(e.CodeStatusInvalid, "Withdrawal order is not in the accountant-review stage: "+order.OrderStatus)
		}
		if !pass {
			if err := s.unfreezeOrder(tx, &order, "accountant review rejected: "+remark); err != nil {
				return err
			}
			return tx.Model(&model.WithdrawOrder{}).Where("id = ?", orderID).
				Updates(map[string]interface{}{
					"order_status":        model.WithdrawFailed,
					"fund_audit_operator": operatorID,
					"fail_reason":         "accountant review rejected: " + remark,
					"update_time":         gorm.Expr("now()"),
				}).Error
		}
		// review passed: mark broadcasting inside the transaction first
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
	// broadcast on-chain outside the transaction (avoid RPC inside a DB transaction); failures are handled by the callback
	_, serr := s.gw.SubmitWithdraw(order.ID, order.TargetAddress, s.ToRawAmount(order.Amount))
	return serr
}

// OnTxStatus is the chain transaction status callback (registered with the transaction gateway).
//
//	CONFIRMED       → debit the frozen balance, mark the order successful
//	FAILED          → unfreeze automatically, mark the order failed, create a failure work order
//	PENDING_TIMEOUT → order timed out, funds stay frozen, create a work order for manual decision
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
			return nil // concurrency guard
		}
		// official debit: frozen -= amount and total -= amount
		if err := s.ledger.DebitFrozen(tx, FlowParam{
			AccountID:   order.AccountID,
			AssetSymbol: order.AssetSymbol,
			Amount:      order.Amount,
			FlowType:    model.FlowTypeWithdraw,
			BizType:     "WITHDRAW_ORDER",
			BizID:       order.ID,
			Remark:      "withdrawal successful debit " + order.OrderNo,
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
		// chain transaction failed: automatically unfreeze the user balance (failure scenario 7)
		if err := s.unfreezeOrder(tx, &order, "chain transaction failed"); err != nil {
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
				"fail_reason":  "Transaction pending unmined for too long, funds remain frozen, awaiting manual decision",
				"update_time":  gorm.Expr("now()"),
			}).Error
	})
	if err == nil {
		_, _ = s.wo.Create(0, CreateParam{
			WorkType:    model.WorkTypeWithdrawFail,
			BizType:     "WITHDRAW_ORDER",
			BizID:       orderID,
			Description: fmt.Sprintf("Withdrawal order #%d transaction pending timeout, decide manually to resend or cancel (balance stays frozen)", orderID),
		})
	}
	return err
}

// Cancel manually cancels a timed-out withdrawal: unfreeze + mark failed
func (s *WithdrawService) Cancel(orderID, operatorID int64) error {
	err := s.db.Transaction(func(tx *gorm.DB) error {
		var order model.WithdrawOrder
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&order, "id = ?", orderID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return e.New(e.CodeNotFound, "Withdrawal order not found")
			}
			return err
		}
		if order.OrderStatus != model.WithdrawPendingTimeout && order.OrderStatus != model.WithdrawBroadcasting {
			return e.New(e.CodeStatusInvalid, "Only timed-out/broadcasting withdrawal orders can be cancelled: "+order.OrderStatus)
		}
		if err := s.unfreezeOrder(tx, &order, "manual cancel"); err != nil {
			return err
		}
		return tx.Model(&model.WithdrawOrder{}).Where("id = ?", orderID).
			Updates(map[string]interface{}{
				"order_status": model.WithdrawFailed,
				"fail_reason":  "manual cancel (operator #" + fmt.Sprintf("%d", operatorID) + ")",
				"update_time":  gorm.Expr("now()"),
			}).Error
	})
	return err
}

// Rebroadcast manually resends a timed-out withdrawal.
func (s *WithdrawService) Rebroadcast(orderID int64) error {
	var order model.WithdrawOrder
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&order, "id = ?", orderID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return e.New(e.CodeNotFound, "Withdrawal order not found")
			}
			return err
		}
		if order.OrderStatus != model.WithdrawPendingTimeout {
			return e.New(e.CodeStatusInvalid, "Only timed-out withdrawal orders can be resent: "+order.OrderStatus)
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

// unfreezeOrder unfreezes the withdrawal-frozen funds (inside a transaction)
func (s *WithdrawService) unfreezeOrder(tx *gorm.DB, order *model.WithdrawOrder, reason string) error {
	return s.ledger.Unfreeze(tx, FlowParam{
		AccountID:   order.AccountID,
		AssetSymbol: order.AssetSymbol,
		Amount:      order.Amount,
		FlowType:    model.FlowTypeUnfreeze,
		BizType:     "WITHDRAW_ORDER",
		BizID:       order.ID,
		Remark:      "withdrawal unfreeze " + order.OrderNo + " reason:" + reason,
	})
}

// List lists withdrawal orders with pagination.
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

// Get returns withdrawal order details.
func (s *WithdrawService) Get(id int64) (*model.WithdrawOrder, error) {
	var o model.WithdrawOrder
	err := s.db.First(&o, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, e.New(e.CodeNotFound, "Withdrawal order not found")
	}
	return &o, err
}
