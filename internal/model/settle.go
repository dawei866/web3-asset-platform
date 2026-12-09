package model

import (
	"time"

	"github.com/shopspring/decimal"
)

// ---- 稳定币结算状态 ----
const (
	SettleWaitAudit    = "WAIT_AUDIT"    // 待审核
	SettleAuditPass    = "AUDIT_PASS"    // 审核通过（已广播）
	SettleChainSuccess = "CHAIN_SUCCESS" // 链上成功（终态）
	SettleChainFail    = "CHAIN_FAIL"    // 链上失败（终态）
)

// ---- 对账类型 ----
const (
	CheckTypeCexWallet     = "CEX_WALLET"     // 链上热钱包 vs 用户负债和
	CheckTypeStableSpecial = "STABLE_SPECIAL" // 链上稳定币专户 vs 台账专户
	CheckTypeRwa           = "RWA"            // 链上凭证总量 vs 台账份额
)

// ---- 对账结果 ----
const (
	CheckResultEqual          = "EQUAL"           // 平账
	CheckResultSideAccount    = "SIDE_ACCOUNT"    // 单边账
	CheckResultAmountNotMatch = "AMOUNT_NOT_MATCH" // 金额不符
)

// ---- 工单类型 ----
const (
	WorkTypeFundDiff      = "FUND_DIFF"       // 资金差异
	WorkTypeWithdrawFail  = "WITHDRAW_FAIL"   // 提现失败/超时告警
	WorkTypeBlockRollback = "BLOCK_ROLLBACK"  // 区块回滚
	WorkTypeRwaRedeemFail = "RWA_REDEEM_FAIL" // RWA赎回失败
	WorkTypeRiskAlert     = "RISK_ALERT"      // 风控预警（风险标签地址命中）
)

// ---- 工单状态 ----
const (
	WorkOrderPending    = "PENDING"    // 待处理
	WorkOrderProcessing = "PROCESSING" // 处理中
	WorkOrderReview     = "REVIEW"     // 待复核
	WorkOrderFinished   = "FINISHED"   // 已完结
)

// StablecoinSettleOrder 稳定币结算申请单表 t_stablecoin_settle_order
type StablecoinSettleOrder struct {
	ID              int64           `json:"id" gorm:"primaryKey"`
	SettleNo        string          `json:"settle_no"`
	BizType         string          `json:"biz_type"` // RWA_REDEEM/OTHER
	BizID           int64           `json:"biz_id"`
	ChainID         int64           `json:"chain_id"`
	AssetSymbol     string          `json:"asset_symbol"`
	Amount          decimal.Decimal `json:"amount"`
	ReceiverAddress string          `json:"receiver_address"`
	Status          string          `json:"status"`
	AuditOperator   int64           `json:"audit_operator"`
	ChainTxID       *int64          `json:"chain_tx_id"`
	CreateTime      time.Time       `gorm:"autoCreateTime" json:"create_time"`
	UpdateTime      time.Time       `gorm:"autoUpdateTime" json:"update_time"`
}

func (StablecoinSettleOrder) TableName() string { return "t_stablecoin_settle_order" }

// CheckRecord 对账记录表 t_check_record
type CheckRecord struct {
	ID            int64           `json:"id" gorm:"primaryKey"`
	CheckNo       string          `json:"check_no"`
	CheckType     string          `json:"check_type"`
	CheckTime     time.Time       `json:"check_time"`
	ChainBalance  decimal.Decimal `json:"chain_balance"`
	LedgerBalance decimal.Decimal `json:"ledger_balance"`
	CheckResult   string          `json:"check_result"`
	CreateTime    time.Time       `gorm:"autoCreateTime" json:"create_time"`
}

func (CheckRecord) TableName() string { return "t_check_record" }

// WorkOrder 工单表 t_work_order（差异/告警全生命周期，appendNote留痕）
type WorkOrder struct {
	ID             int64     `json:"id" gorm:"primaryKey"`
	OrderNo        string    `json:"order_no"`
	WorkType       string    `json:"work_type"`
	BizType        string    `json:"biz_type"`
	BizID          int64     `json:"biz_id"`
	Description    string    `json:"description"`
	Status         string    `json:"status"`
	CreateOperator int64     `json:"create_operator"`
	HandleOperator int64     `json:"handle_operator"`
	ReviewOperator int64     `json:"review_operator"`
	HandleNote     string    `json:"handle_note"`
	CreateTime     time.Time `gorm:"autoCreateTime" json:"create_time"`
	UpdateTime     time.Time `gorm:"autoUpdateTime" json:"update_time"`
}

func (WorkOrder) TableName() string { return "t_work_order" }
