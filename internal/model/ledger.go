package model

import (
	"time"

	"github.com/shopspring/decimal"
)

// ---- 账户类型 ----
const (
	AccountTypeUser          = "USER"                 // 用户负债账户
	AccountTypePlatformHot   = "PLATFORM_HOT"         // 平台热钱包账户
	AccountTypeRwaSpecial    = "RWA_SPECIAL"          // RWA资产专户
	AccountTypeStableSpecial = "STABLE_COIN_SPECIAL"  // 稳定币结算专户
)

// ---- 资产符号 ----
const (
	AssetUSDC   = "USDC"    // 稳定币
	AssetRwaNft = "RWA_NFT" // RWA凭证
)

// ---- 资金流水类型 ----
const (
	FlowTypeRecharge    = "RECHARGE"     // 充值入账（正）
	FlowTypeWithdraw    = "WITHDRAW"     // 提现扣减（负）
	FlowTypeFreeze      = "FREEZE"       // 冻结（正→frozen）
	FlowTypeUnfreeze    = "UNFREEZE"     // 解冻（负→frozen）
	FlowTypeRedRollback = "RED_ROLLBACK" // 冲红（原流水取反）
	FlowTypeSettlePay   = "SETTLE_PAY"   // 稳定币结算支付（负）
	FlowTypeRwaMint     = "RWA_MINT"     // RWA凭证入账（正）
	FlowTypeRwaBurn     = "RWA_BURN"     // RWA凭证销毁扣减（负）
)

// Account 用户&专户账户表 t_account
type Account struct {
	ID             int64     `json:"id" gorm:"primaryKey"`
	AccountType    string    `json:"account_type"`
	ExternalUserID string    `json:"external_user_id"` // 用户侧id（演示模式下同时作为充值地址）
	Memo           string    `json:"memo"`
	CreateTime     time.Time `gorm:"autoCreateTime" json:"create_time"`
	UpdateTime     time.Time `gorm:"autoUpdateTime" json:"update_time"`
}

func (Account) TableName() string { return "t_account" }

// AccountBalance 账户资产余额表 t_account_balance
type AccountBalance struct {
	ID               int64           `json:"id" gorm:"primaryKey"`
	AccountID        int64           `json:"account_id"`
	AssetSymbol      string          `json:"asset_symbol"`
	TotalBalance     decimal.Decimal `json:"total_balance"`
	FrozenBalance    decimal.Decimal `json:"frozen_balance"`
	AvailableBalance decimal.Decimal `json:"available_balance" gorm:"->"` // 生成列(total-frozen)，只读
	CreateTime       time.Time       `gorm:"autoCreateTime" json:"create_time"`
	UpdateTime       time.Time       `gorm:"autoUpdateTime" json:"update_time"`
}

func (AccountBalance) TableName() string { return "t_account_balance" }

// FundFlow 资金流水表 t_fund_flow：只插入，禁止 UPDATE/DELETE（DB触发器兜底）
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

// AccountSnapshot 每日余额快照表 t_account_snapshot（对账基线）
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
