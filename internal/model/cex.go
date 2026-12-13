package model

import (
	"time"

	"github.com/shopspring/decimal"
)

// ---- deposit order statuses ----
const (
	RechargeWaitConfirm = "WAIT_CONFIRM" // awaiting confirmation (below threshold)
	RechargeSuccess     = "SUCCESS"      // credited
	RechargeRollback    = "ROLLBACK"     // reverted by a chain reorg (reversed)
)

// ---- withdrawal order statuses ----
const (
	WithdrawDraft          = "DRAFT"           // draft
	WithdrawRiskAudit      = "RISK_AUDIT"      // risk control first review (large amounts)
	WithdrawAccountAudit   = "ACCOUNT_AUDIT"   // accountant review
	WithdrawBroadcasting   = "BROADCASTING"    // broadcast on-chain in progress
	WithdrawSuccess        = "SUCCESS"         // success (terminal)
	WithdrawFailed         = "FAILED"          // failed (terminal)
	WithdrawPendingTimeout = "PENDING_TIMEOUT" // on-chain timeout (awaiting manual decision)
)

// RechargeOrder is the user deposit order table t_recharge_order ((tx_hash,log_index) unique idempotency).
type RechargeOrder struct {
	ID               int64           `json:"id" gorm:"primaryKey"`
	OrderNo          string          `json:"order_no"`
	ChainID          int64           `json:"chain_id"`
	TxHash           string          `json:"tx_hash"`
	LogIndex         int64           `json:"log_index"`
	FromAddress      string          `json:"from_address"`
	ContractAddress  string          `json:"contract_address"`
	AssetSymbol      string          `json:"asset_symbol"`
	Amount           decimal.Decimal `json:"amount"`
	TargetAccountID  int64           `json:"target_account_id"`
	ConfirmThreshold int             `json:"confirm_threshold"`
	CurrentConfirm   int             `json:"current_confirm"`
	OrderStatus      string          `json:"order_status"`
	CreateTime       time.Time       `gorm:"autoCreateTime" json:"create_time"`
	UpdateTime       time.Time       `gorm:"autoUpdateTime" json:"update_time"`
}

func (RechargeOrder) TableName() string { return "t_recharge_order" }

// WithdrawOrder is the user withdrawal request table t_withdraw_order.
type WithdrawOrder struct {
	ID                int64           `json:"id" gorm:"primaryKey"`
	OrderNo           string          `json:"order_no"`
	ChainID           int64           `json:"chain_id"`
	AccountID         int64           `json:"account_id"`
	AssetSymbol       string          `json:"asset_symbol"`
	Amount            decimal.Decimal `json:"amount"`
	TargetAddress     string          `json:"target_address"`
	OrderStatus       string          `json:"order_status"`
	RiskAuditOperator int64           `json:"risk_audit_operator"`
	FundAuditOperator int64           `json:"fund_audit_operator"`
	ChainTxID         *int64          `json:"chain_tx_id"` // linked t_chain_broadcast_tx.id
	FailReason        string          `json:"fail_reason"`
	CreateTime        time.Time       `gorm:"autoCreateTime" json:"create_time"`
	UpdateTime        time.Time       `gorm:"autoUpdateTime" json:"update_time"`
}

func (WithdrawOrder) TableName() string { return "t_withdraw_order" }

// withdrawTransitions is the legal transition table of the withdrawal state machine (anything outside the whitelist is rejected).
var withdrawTransitions = map[string][]string{
	WithdrawDraft:          {WithdrawRiskAudit, WithdrawAccountAudit},
	WithdrawRiskAudit:      {WithdrawAccountAudit, WithdrawFailed},
	WithdrawAccountAudit:   {WithdrawBroadcasting, WithdrawFailed},
	WithdrawBroadcasting:   {WithdrawSuccess, WithdrawFailed, WithdrawPendingTimeout},
	WithdrawPendingTimeout: {WithdrawBroadcasting, WithdrawFailed}, // manual re-broadcast / manual cancel
	// terminal states: SUCCESS / FAILED have no outgoing edges
}

// CanWithdrawTransit validates whether a withdrawal order status transition is legal.
func CanWithdrawTransit(from, to string) bool {
	for _, next := range withdrawTransitions[from] {
		if next == to {
			return true
		}
	}
	return false
}
