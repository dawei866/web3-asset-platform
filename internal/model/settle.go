package model

import (
	"time"

	"github.com/shopspring/decimal"
)

// ---- stablecoin settlement statuses ----
const (
	SettleWaitAudit    = "WAIT_AUDIT"    // awaiting review
	SettleAuditPass    = "AUDIT_PASS"    // review passed (broadcast)
	SettleChainSuccess = "CHAIN_SUCCESS" // on-chain success (terminal)
	SettleChainFail    = "CHAIN_FAIL"    // on-chain failure (terminal)
)

// ---- reconciliation types ----
const (
	CheckTypeCexWallet     = "CEX_WALLET"     // on-chain hot wallet vs sum of user liabilities
	CheckTypeStableSpecial = "STABLE_SPECIAL" // on-chain stablecoin account vs ledger dedicated account
	CheckTypeRwa           = "RWA"            // on-chain certificates vs ledger shares
)

// ---- reconciliation results ----
const (
	CheckResultEqual          = "EQUAL"            // balanced
	CheckResultSideAccount    = "SIDE_ACCOUNT"     // one-sided entry
	CheckResultAmountNotMatch = "AMOUNT_NOT_MATCH" // amounts do not match
)

// ---- work order types ----
const (
	WorkTypeFundDiff      = "FUND_DIFF"       // fund difference
	WorkTypeWithdrawFail  = "WITHDRAW_FAIL"   // withdrawal failure/timeout alert
	WorkTypeBlockRollback = "BLOCK_ROLLBACK"  // block rollback
	WorkTypeRwaRedeemFail = "RWA_REDEEM_FAIL" // RWA redemption failure
	WorkTypeRiskAlert     = "RISK_ALERT"      // risk alert (risky address tag hit)
)

// ---- work order statuses ----
const (
	WorkOrderPending    = "PENDING"    // pending
	WorkOrderProcessing = "PROCESSING" // processing
	WorkOrderReview     = "REVIEW"     // awaiting review
	WorkOrderFinished   = "FINISHED"   // finished
)

// StablecoinSettleOrder is the stablecoin settlement request table t_stablecoin_settle_order.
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

// CheckRecord is the reconciliation record table t_check_record.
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

// WorkOrder is the work order table t_work_order (full lifecycle of differences/alerts, with appendNote audit trail).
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
