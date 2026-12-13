package model

import (
	"time"

	"github.com/shopspring/decimal"
)

// ---- account types ----
const (
	AccountTypeUser          = "USER"                // user liability account
	AccountTypePlatformHot   = "PLATFORM_HOT"        // platform hot wallet account
	AccountTypeRwaSpecial    = "RWA_SPECIAL"         // RWA asset dedicated account
	AccountTypeStableSpecial = "STABLE_COIN_SPECIAL" // stablecoin settlement dedicated account
)

// ---- asset symbols ----
const (
	AssetUSDC   = "USDC"    // stablecoin
	AssetRwaNft = "RWA_NFT" // RWA certificate
)

// ---- fund flow types ----
const (
	FlowTypeRecharge    = "RECHARGE"     // deposit crediting (positive)
	FlowTypeWithdraw    = "WITHDRAW"     // withdrawal deduction (negative)
	FlowTypeFreeze      = "FREEZE"       // freeze (positive → frozen)
	FlowTypeUnfreeze    = "UNFREEZE"     // unfreeze (negative → frozen)
	FlowTypeRedRollback = "RED_ROLLBACK" // reversal entry (negation of the original flow)
	FlowTypeSettlePay   = "SETTLE_PAY"   // stablecoin settlement payment (negative)
	FlowTypeRwaMint     = "RWA_MINT"     // RWA certificate crediting (positive)
	FlowTypeRwaBurn     = "RWA_BURN"     // RWA certificate burn deduction (negative)
)

// Account is the user & dedicated account table t_account.
type Account struct {
	ID             int64     `json:"id" gorm:"primaryKey"`
	AccountType    string    `json:"account_type"`
	ExternalUserID string    `json:"external_user_id"` // user-side id (also used as the deposit address in demo mode)
	Memo           string    `json:"memo"`
	CreateTime     time.Time `gorm:"autoCreateTime" json:"create_time"`
	UpdateTime     time.Time `gorm:"autoUpdateTime" json:"update_time"`
}

func (Account) TableName() string { return "t_account" }

// AccountBalance is the account asset balance table t_account_balance.
type AccountBalance struct {
	ID               int64           `json:"id" gorm:"primaryKey"`
	AccountID        int64           `json:"account_id"`
	AssetSymbol      string          `json:"asset_symbol"`
	TotalBalance     decimal.Decimal `json:"total_balance"`
	FrozenBalance    decimal.Decimal `json:"frozen_balance"`
	AvailableBalance decimal.Decimal `json:"available_balance" gorm:"->"` // generated column (total-frozen), read-only
	CreateTime       time.Time       `gorm:"autoCreateTime" json:"create_time"`
	UpdateTime       time.Time       `gorm:"autoUpdateTime" json:"update_time"`
}

func (AccountBalance) TableName() string { return "t_account_balance" }

// FundFlow is the fund flow table t_fund_flow: insert-only, UPDATE/DELETE forbidden (DB trigger enforcement).
type FundFlow struct {
	ID          int64           `json:"id" gorm:"primaryKey"`
	FlowNo      string          `json:"flow_no"`
	AccountID   int64           `json:"account_id"`
	AssetSymbol string          `json:"asset_symbol"`
	FlowType    string          `json:"flow_type"`
	Amount      decimal.Decimal `json:"amount"`
	PreBalance  decimal.Decimal `json:"pre_balance"`
	PostBalance decimal.Decimal `json:"post_balance"`
	BizType     string          `json:"biz_type"`
	BizID       int64           `json:"biz_id"`
	TxHash      string          `json:"tx_hash"`
	Remark      string          `json:"remark"`
	CreateTime  time.Time       `gorm:"autoCreateTime" json:"create_time"`
}

func (FundFlow) TableName() string { return "t_fund_flow" }

// AccountSnapshot is the daily balance snapshot table t_account_snapshot (reconciliation baseline).
type AccountSnapshot struct {
	ID            int64           `json:"id" gorm:"primaryKey"`
	SnapshotDate  string          `json:"snapshot_date"` // YYYY-MM-DD
	AccountID     int64           `json:"account_id"`
	AssetSymbol   string          `json:"asset_symbol"`
	TotalBalance  decimal.Decimal `json:"total_balance"`
	FrozenBalance decimal.Decimal `json:"frozen_balance"`
	CreateTime    time.Time       `gorm:"autoCreateTime" json:"create_time"`
}

func (AccountSnapshot) TableName() string { return "t_account_snapshot" }
