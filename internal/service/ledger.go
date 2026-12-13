// Package service is the business service layer.
// ledger.go implements the fund ledger core (financial-grade rules):
//   - every fund movement generates a unique flow record (insert-only; modifying/deleting history is forbidden)
//   - pre/post balances are fully recorded; erroneous entries are always offset by reversal entries
//   - concurrency-safe: balance row locks (SELECT FOR UPDATE) guarantee no over-debiting
package service

import (
	"errors"
	"fmt"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"web3-asset-platform/internal/model"
	"web3-asset-platform/internal/pkg/e"
	"web3-asset-platform/internal/pkg/u"
)

var zero = decimal.Zero

// LedgerService is the fund ledger center.
type LedgerService struct {
	db *gorm.DB
}

// NewLedgerService constructs the service.
func NewLedgerService(db *gorm.DB) *LedgerService { return &LedgerService{db: db} }

// FlowParam carries booking parameters (Amount must always be positive; direction is decided by FlowType).
type FlowParam struct {
	AccountID   int64
	AssetSymbol string
	Amount      decimal.Decimal
	FlowType    string
	BizType     string
	BizID       int64
	TxHash      string
	Remark      string
}

// lockBalance locks the balance row; initializes it to 0 when missing.
func (s *LedgerService) lockBalance(tx *gorm.DB, accountID int64, symbol string) (*model.AccountBalance, error) {
	var bal model.AccountBalance
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("account_id = ? AND asset_symbol = ?", accountID, symbol).
		First(&bal).Error
	if err == nil {
		return &bal, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	// initialize the balance row (unique constraint as concurrency fallback)
	init := model.AccountBalance{
		AccountID:     accountID,
		AssetSymbol:   symbol,
		TotalBalance:  zero,
		FrozenBalance: zero,
	}
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&init).Error; err != nil {
		return nil, err
	}
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("account_id = ? AND asset_symbol = ?", accountID, symbol).
		First(&bal).Error; err != nil {
		return nil, err
	}
	return &bal, nil
}

// insertFlow writes a fund flow record (financial audit requirement: insert-only).
//
//	pre/post are based on total_balance: balance-type flows have post = pre + signedAmount;
//	freeze-type flows (FREEZE/UNFREEZE) leave total unchanged, post = pre, keeping the flow chain
//	continuous and auditable before/after
func (s *LedgerService) insertFlow(tx *gorm.DB, bal *model.AccountBalance, p FlowParam, signedAmount, postTotal decimal.Decimal) error {
	flow := model.FundFlow{
		FlowNo:      u.GenFlowNo(),
		AccountID:   p.AccountID,
		AssetSymbol: p.AssetSymbol,
		FlowType:    p.FlowType,
		Amount:      signedAmount,
		PreBalance:  bal.TotalBalance,
		PostBalance: postTotal,
		BizType:     p.BizType,
		BizID:       p.BizID,
		TxHash:      p.TxHash,
		Remark:      p.Remark,
	}
	return tx.Create(&flow).Error
}

// Credit credits an account: total += amount (deposits/certificate crediting/adjustment top-up)
func (s *LedgerService) Credit(tx *gorm.DB, p FlowParam) error {
	if p.Amount.Sign() <= 0 {
		return e.New(e.CodeParamError, "Credit amount must be greater than 0")
	}
	bal, err := s.lockBalance(tx, p.AccountID, p.AssetSymbol)
	if err != nil {
		return err
	}
	newTotal := bal.TotalBalance.Add(p.Amount)
	if err := s.insertFlow(tx, bal, p, p.Amount, newTotal); err != nil {
		return err
	}
	return tx.Model(&model.AccountBalance{}).Where("id = ?", bal.ID).
		Updates(map[string]interface{}{
			"total_balance": newTotal,
			"update_time":   gorm.Expr("now()"),
		}).Error
}

// Debit debits an account: total -= amount (requires sufficient available balance)
func (s *LedgerService) Debit(tx *gorm.DB, p FlowParam) error {
	if p.Amount.Sign() <= 0 {
		return e.New(e.CodeParamError, "Debit amount must be greater than 0")
	}
	bal, err := s.lockBalance(tx, p.AccountID, p.AssetSymbol)
	if err != nil {
		return err
	}
	available := bal.TotalBalance.Sub(bal.FrozenBalance)
	if available.Cmp(p.Amount) < 0 {
		return e.New(e.CodeRiskRejected, fmt.Sprintf("Insufficient available balance: available=%s need=%s", available.String(), p.Amount.String()))
	}
	newTotal := bal.TotalBalance.Sub(p.Amount)
	if err := s.insertFlow(tx, bal, p, p.Amount.Neg(), newTotal); err != nil {
		return err
	}
	return tx.Model(&model.AccountBalance{}).Where("id = ?", bal.ID).
		Updates(map[string]interface{}{
			"total_balance": newTotal,
			"update_time":   gorm.Expr("now()"),
		}).Error
}

// Freeze freezes funds upfront: frozen += amount (fund lock before withdrawal broadcast, reduces available balance)
func (s *LedgerService) Freeze(tx *gorm.DB, p FlowParam) error {
	if p.Amount.Sign() <= 0 {
		return e.New(e.CodeParamError, "Freeze amount must be greater than 0")
	}
	bal, err := s.lockBalance(tx, p.AccountID, p.AssetSymbol)
	if err != nil {
		return err
	}
	available := bal.TotalBalance.Sub(bal.FrozenBalance)
	if available.Cmp(p.Amount) < 0 {
		return e.New(e.CodeRiskRejected, "Insufficient available balance to freeze")
	}
	newFrozen := bal.FrozenBalance.Add(p.Amount)
	if err := s.insertFlow(tx, bal, p, p.Amount, bal.TotalBalance); err != nil {
		return err
	}
	return tx.Model(&model.AccountBalance{}).Where("id = ?", bal.ID).
		Updates(map[string]interface{}{
			"frozen_balance": newFrozen,
			"update_time":    gorm.Expr("now()"),
		}).Error
}

// Unfreeze unfreezes funds: frozen -= amount (automatically restores the user balance when a chain transaction fails)
func (s *LedgerService) Unfreeze(tx *gorm.DB, p FlowParam) error {
	if p.Amount.Sign() <= 0 {
		return e.New(e.CodeParamError, "Unfreeze amount must be greater than 0")
	}
	bal, err := s.lockBalance(tx, p.AccountID, p.AssetSymbol)
	if err != nil {
		return err
	}
	if bal.FrozenBalance.Cmp(p.Amount) < 0 {
		return e.New(e.CodeInternal, "Insufficient frozen balance to unfreeze")
	}
	newFrozen := bal.FrozenBalance.Sub(p.Amount)
	if err := s.insertFlow(tx, bal, p, p.Amount.Neg(), bal.TotalBalance); err != nil {
		return err
	}
	return tx.Model(&model.AccountBalance{}).Where("id = ?", bal.ID).
		Updates(map[string]interface{}{
			"frozen_balance": newFrozen,
			"update_time":    gorm.Expr("now()"),
		}).Error
}

// DebitFrozen debits frozen funds (official deduction after a withdrawal succeeds on-chain): frozen -= amount and total -= amount
func (s *LedgerService) DebitFrozen(tx *gorm.DB, p FlowParam) error {
	if p.Amount.Sign() <= 0 {
		return e.New(e.CodeParamError, "Debit amount must be greater than 0")
	}
	bal, err := s.lockBalance(tx, p.AccountID, p.AssetSymbol)
	if err != nil {
		return err
	}
	if bal.FrozenBalance.Cmp(p.Amount) < 0 {
		return e.New(e.CodeInternal, "Insufficient frozen balance to debit")
	}
	newTotal := bal.TotalBalance.Sub(p.Amount)
	newFrozen := bal.FrozenBalance.Sub(p.Amount)
	if err := s.insertFlow(tx, bal, p, p.Amount.Neg(), newTotal); err != nil {
		return err
	}
	return tx.Model(&model.AccountBalance{}).Where("id = ?", bal.ID).
		Updates(map[string]interface{}{
			"total_balance":  newTotal,
			"frozen_balance": newFrozen,
			"update_time":    gorm.Expr("now()"),
		}).Error
}

// Reverse creates a reversal entry against the original flow (financial rule: erroneous entries never modify history;
// a new reverse flow is added to offset them).
//   - balance-type flows (deposit/withdrawal/settlement/certificate): restore total
//   - freeze-type flows (freeze/unfreeze): restore frozen
func (s *LedgerService) Reverse(tx *gorm.DB, orig *model.FundFlow, bizType string, bizID int64, remark string) error {
	if orig.FlowType == model.FlowTypeRedRollback {
		return e.New(e.CodeStatusInvalid, "A reversal flow cannot be reversed again")
	}
	bal, err := s.lockBalance(tx, orig.AccountID, orig.AssetSymbol)
	if err != nil {
		return err
	}
	p := FlowParam{
		AccountID:   orig.AccountID,
		AssetSymbol: orig.AssetSymbol,
		Amount:      orig.Amount.Abs(),
		FlowType:    model.FlowTypeRedRollback,
		BizType:     bizType,
		BizID:       bizID,
		TxHash:      orig.TxHash,
		Remark:      "reversal of flow #" + orig.FlowNo + " " + remark,
	}
	updates := map[string]interface{}{"update_time": gorm.Expr("now()")}
	postTotal := bal.TotalBalance
	switch orig.FlowType {
	case model.FlowTypeFreeze, model.FlowTypeUnfreeze:
		// freeze-type: negate frozen_delta (total unchanged)
		newFrozen := bal.FrozenBalance.Add(orig.Amount.Neg()) // original freeze+amt → -amt; original unfreeze-amt → +amt
		if newFrozen.Sign() < 0 {
			return e.New(e.CodeInternal, "Reversal would leave the frozen balance negative, operation forbidden")
		}
		updates["frozen_balance"] = newFrozen
	default:
		// balance-type: negate total_delta (amount carries the sign)
		newTotal := bal.TotalBalance.Add(orig.Amount.Neg())
		if newTotal.Sign() < 0 {
			return e.New(e.CodeInternal, "Reversal would leave the total balance negative, operation forbidden")
		}
		updates["total_balance"] = newTotal
		postTotal = newTotal
	}
	if err := s.insertFlow(tx, bal, p, orig.Amount.Neg(), postTotal); err != nil {
		return err
	}
	return tx.Model(&model.AccountBalance{}).Where("id = ?", bal.ID).Updates(updates).Error
}

// GetBalance queries an account balance (including the available-balance generated column)
func (s *LedgerService) GetBalance(accountID int64, symbol string) (*model.AccountBalance, error) {
	var bal model.AccountBalance
	err := s.db.Where("account_id = ? AND asset_symbol = ?", accountID, symbol).First(&bal).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return &model.AccountBalance{
			AccountID:        accountID,
			AssetSymbol:      symbol,
			TotalBalance:     zero,
			FrozenBalance:    zero,
			AvailableBalance: zero,
		}, nil
	}
	return &bal, err
}

// ListBalances queries all asset balances of an account.
func (s *LedgerService) ListBalances(accountID int64) ([]model.AccountBalance, error) {
	var list []model.AccountBalance
	err := s.db.Where("account_id = ?", accountID).Find(&list).Error
	return list, err
}

// ListFlows queries fund flows (paginated, read-only).
func (s *LedgerService) ListFlows(accountID int64, pageNum, pageSize int) (int64, []model.FundFlow, error) {
	q := s.db.Model(&model.FundFlow{})
	if accountID > 0 {
		q = q.Where("account_id = ?", accountID)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return 0, nil, err
	}
	var list []model.FundFlow
	err := q.Order("id DESC").Offset((pageNum - 1) * pageSize).Limit(pageSize).Find(&list).Error
	return total, list, err
}

// SumUserBalances sums user liabilities (reconciliation dimension: CEX custody wallet)
func (s *LedgerService) SumUserBalances(symbol string) (decimal.Decimal, error) {
	var res *decimal.Decimal
	err := s.db.Model(&model.AccountBalance{}).
		Select("COALESCE(SUM(total_balance),0)").
		Joins("JOIN t_account a ON a.id = t_account_balance.account_id AND a.account_type = ?", model.AccountTypeUser).
		Where("t_account_balance.asset_symbol = ?", symbol).
		Scan(&res).Error
	if err != nil || res == nil {
		return zero, err
	}
	return *res, nil
}

// SumAccountBalances sums balances of a given account type (used for reconciliation)
func (s *LedgerService) SumAccountBalances(symbol, accountType string) (decimal.Decimal, error) {
	var res *decimal.Decimal
	err := s.db.Model(&model.AccountBalance{}).
		Select("COALESCE(SUM(total_balance),0)").
		Joins("JOIN t_account a ON a.id = t_account_balance.account_id AND a.account_type = ?", accountType).
		Where("t_account_balance.asset_symbol = ?", symbol).
		Scan(&res).Error
	if err != nil || res == nil {
		return zero, err
	}
	return *res, nil
}

// SumAssetBalances sums an asset across all accounts (RWA reconciliation dimension: ledger certificate shares)
func (s *LedgerService) SumAssetBalances(symbol string) (decimal.Decimal, error) {
	var res *decimal.Decimal
	err := s.db.Model(&model.AccountBalance{}).
		Select("COALESCE(SUM(total_balance),0)").
		Where("asset_symbol = ?", symbol).
		Scan(&res).Error
	if err != nil || res == nil {
		return zero, err
	}
	return *res, nil
}

// SnapshotAll generates the daily snapshot for all balances (idempotent: re-running on the same day overwrites with the latest values)
func (s *LedgerService) SnapshotAll(date string) (int, error) {
	var balances []model.AccountBalance
	if err := s.db.Find(&balances).Error; err != nil {
		return 0, err
	}
	n := 0
	for _, b := range balances {
		snap := model.AccountSnapshot{
			SnapshotDate:  date,
			AccountID:     b.AccountID,
			AssetSymbol:   b.AssetSymbol,
			TotalBalance:  b.TotalBalance,
			FrozenBalance: b.FrozenBalance,
		}
		err := s.db.Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "snapshot_date"}, {Name: "account_id"}, {Name: "asset_symbol"}},
			DoUpdates: clause.Assignments(map[string]interface{}{
				"total_balance":  b.TotalBalance,
				"frozen_balance": b.FrozenBalance,
			}),
		}).Create(&snap).Error
		if err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// DB exposes the underlying db (used only by services in the same layer)
func (s *LedgerService) DB() *gorm.DB { return s.db }
