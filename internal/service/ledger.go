// Package service 业务服务层。
// ledger.go 资金台账核心（金融级规则）：
//   - 每笔资金变动生成唯一流水（只插入，禁止修改/删除历史）
//   - 变动前余额/变动后余额 全量记录，错账一律冲红抵消
//   - 并发安全：余额行锁（SELECT FOR UPDATE）保证不超扣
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

// LedgerService 资金台账中心
type LedgerService struct {
	db *gorm.DB
}

// NewLedgerService 构造
func NewLedgerService(db *gorm.DB) *LedgerService { return &LedgerService{db: db} }

// FlowParam 记账参数（Amount 一律传正数，方向由 FlowType 决定）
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

// lockBalance 行锁余额记录；不存在则初始化为0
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
	// 初始化余额行（并发下唯一约束兜底）
	init := model.AccountBalance{
		AccountID:    accountID,
		AssetSymbol:  symbol,
		TotalBalance: zero,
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

// insertFlow 写入资金流水（金融审计要求：只插入）
//   pre/post 以 total_balance 为准：余额类流水 post = pre + signedAmount；
//   冻结类流水（FREEZE/UNFREEZE）不动 total，post = pre，保证前后流水链式连续可审计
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

// Credit 入账：total += amount（充值/凭证入账/调账回补）
func (s *LedgerService) Credit(tx *gorm.DB, p FlowParam) error {
	if p.Amount.Sign() <= 0 {
		return e.New(e.CodeParamError, "入账金额必须大于0")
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
			"update_time":  gorm.Expr("now()"),
		}).Error
}

// Debit 出账：total -= amount（要求可用余额充足）
func (s *LedgerService) Debit(tx *gorm.DB, p FlowParam) error {
	if p.Amount.Sign() <= 0 {
		return e.New(e.CodeParamError, "扣减金额必须大于0")
	}
	bal, err := s.lockBalance(tx, p.AccountID, p.AssetSymbol)
	if err != nil {
		return err
	}
	available := bal.TotalBalance.Sub(bal.FrozenBalance)
	if available.Cmp(p.Amount) < 0 {
		return e.New(e.CodeRiskRejected, fmt.Sprintf("可用余额不足: available=%s need=%s", available.String(), p.Amount.String()))
	}
	newTotal := bal.TotalBalance.Sub(p.Amount)
	if err := s.insertFlow(tx, bal, p, p.Amount.Neg(), newTotal); err != nil {
		return err
	}
	return tx.Model(&model.AccountBalance{}).Where("id = ?", bal.ID).
		Updates(map[string]interface{}{
			"total_balance": newTotal,
			"update_time":  gorm.Expr("now()"),
		}).Error
}

// Freeze 冻结预扣：frozen += amount（提现广播前资金锁，可用余额减少）
func (s *LedgerService) Freeze(tx *gorm.DB, p FlowParam) error {
	if p.Amount.Sign() <= 0 {
		return e.New(e.CodeParamError, "冻结金额必须大于0")
	}
	bal, err := s.lockBalance(tx, p.AccountID, p.AssetSymbol)
	if err != nil {
		return err
	}
	available := bal.TotalBalance.Sub(bal.FrozenBalance)
	if available.Cmp(p.Amount) < 0 {
		return e.New(e.CodeRiskRejected, "可用余额不足，无法冻结")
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

// Unfreeze 解冻：frozen -= amount（链交易失败自动回退用户余额）
func (s *LedgerService) Unfreeze(tx *gorm.DB, p FlowParam) error {
	if p.Amount.Sign() <= 0 {
		return e.New(e.CodeParamError, "解冻金额必须大于0")
	}
	bal, err := s.lockBalance(tx, p.AccountID, p.AssetSymbol)
	if err != nil {
		return err
	}
	if bal.FrozenBalance.Cmp(p.Amount) < 0 {
		return e.New(e.CodeInternal, "冻结余额不足，无法解冻")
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

// DebitFrozen 扣减冻结（提现链上成功后正式扣款）：frozen -= amount 且 total -= amount
func (s *LedgerService) DebitFrozen(tx *gorm.DB, p FlowParam) error {
	if p.Amount.Sign() <= 0 {
		return e.New(e.CodeParamError, "扣减金额必须大于0")
	}
	bal, err := s.lockBalance(tx, p.AccountID, p.AssetSymbol)
	if err != nil {
		return err
	}
	if bal.FrozenBalance.Cmp(p.Amount) < 0 {
		return e.New(e.CodeInternal, "冻结余额不足，无法扣减")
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

// Reverse 冲红：对原流水做反向记账（金融规则：错账不修改历史，只新增反向流水抵消）
//   - 余额类流水（充值/提现/结算/凭证）：恢复 total
//   - 冻结类流水（冻结/解冻）：恢复 frozen
func (s *LedgerService) Reverse(tx *gorm.DB, orig *model.FundFlow, bizType string, bizID int64, remark string) error {
	if orig.FlowType == model.FlowTypeRedRollback {
		return e.New(e.CodeStatusInvalid, "冲红流水不允许再次冲红")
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
		Remark:      "冲红原流水#" + orig.FlowNo + " " + remark,
	}
	updates := map[string]interface{}{"update_time": gorm.Expr("now()")}
	postTotal := bal.TotalBalance
	switch orig.FlowType {
	case model.FlowTypeFreeze, model.FlowTypeUnfreeze:
		// 冻结类：frozen_delta 取反（total 不变）
		newFrozen := bal.FrozenBalance.Add(orig.Amount.Neg()) // 原冻结+amt → -amt；原解冻-amt → +amt
		if newFrozen.Sign() < 0 {
			return e.New(e.CodeInternal, "冲红后冻结余额为负，禁止操作")
		}
		updates["frozen_balance"] = newFrozen
	default:
		// 余额类：total_delta 取反（amount 自带符号）
		newTotal := bal.TotalBalance.Add(orig.Amount.Neg())
		if newTotal.Sign() < 0 {
			return e.New(e.CodeInternal, "冲红后总余额为负，禁止操作")
		}
		updates["total_balance"] = newTotal
		postTotal = newTotal
	}
	if err := s.insertFlow(tx, bal, p, orig.Amount.Neg(), postTotal); err != nil {
		return err
	}
	return tx.Model(&model.AccountBalance{}).Where("id = ?", bal.ID).Updates(updates).Error
}

// GetBalance 查询账户余额（含可用余额生成列）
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

// ListBalances 查询账户全部资产余额
func (s *LedgerService) ListBalances(accountID int64) ([]model.AccountBalance, error) {
	var list []model.AccountBalance
	err := s.db.Where("account_id = ?", accountID).Find(&list).Error
	return list, err
}

// ListFlows 资金流水查询（分页，只读）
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

// SumUserBalances 用户负债总和（对账用：CEX托管钱包对账维度）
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

// SumAccountBalances 指定账户类型的余额总和（对账用）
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

// SumAssetBalances 全部账户某资产余额总和（RWA对账维度：台账凭证份额）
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

// SnapshotAll 为所有余额生成当日快照（幂等：当日重复执行则覆盖为最新值）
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
			Columns:   []clause.Column{{Name: "snapshot_date"}, {Name: "account_id"}, {Name: "asset_symbol"}},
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

// DB 暴露底层db（仅同层服务使用）
func (s *LedgerService) DB() *gorm.DB { return s.db }
