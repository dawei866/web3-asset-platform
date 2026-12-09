package model

import (
	"time"

	"github.com/shopspring/decimal"
)

// ---- 充值订单状态 ----
const (
	RechargeWaitConfirm = "WAIT_CONFIRM" // 待确认（确认数未达阈值）
	RechargeSuccess     = "SUCCESS"      // 已入账
	RechargeRollback    = "ROLLBACK"     // 已被链重组回滚（冲红）
)

// ---- 提现订单状态 ----
const (
	WithdrawDraft          = "DRAFT"           // 草稿
	WithdrawRiskAudit      = "RISK_AUDIT"      // 风控初审（大额）
	WithdrawAccountAudit   = "ACCOUNT_AUDIT"   // 会计复核
	WithdrawBroadcasting   = "BROADCASTING"    // 已广播上链中
	WithdrawSuccess        = "SUCCESS"         // 成功（终态）
	WithdrawFailed         = "FAILED"          // 失败（终态）
	WithdrawPendingTimeout = "PENDING_TIMEOUT" // 链上超时（待人工决策）
)

// RechargeOrder 用户充值订单表 t_recharge_order（(tx_hash,log_index) 唯一幂等）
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

// WithdrawOrder 用户提现申请单表 t_withdraw_order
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
	ChainTxID         *int64          `json:"chain_tx_id"` // 关联 t_chain_broadcast_tx.id
	FailReason        string          `json:"fail_reason"`
	CreateTime        time.Time       `gorm:"autoCreateTime" json:"create_time"`
	UpdateTime        time.Time       `gorm:"autoUpdateTime" json:"update_time"`
}

func (WithdrawOrder) TableName() string { return "t_withdraw_order" }

// withdrawTransitions 提现状态机合法流转表（白名单外一律拒绝）
var withdrawTransitions = map[string][]string{
	WithdrawDraft:        {WithdrawRiskAudit, WithdrawAccountAudit},
	WithdrawRiskAudit:    {WithdrawAccountAudit, WithdrawFailed},
	WithdrawAccountAudit: {WithdrawBroadcasting, WithdrawFailed},
	WithdrawBroadcasting: {WithdrawSuccess, WithdrawFailed, WithdrawPendingTimeout},
	WithdrawPendingTimeout: {WithdrawBroadcasting, WithdrawFailed}, // 人工重广播 / 人工撤销
	// 终态：SUCCESS / FAILED 无出边
}

// CanWithdrawTransit 校验提现单状态流转是否合法
func CanWithdrawTransit(from, to string) bool {
	for _, next := range withdrawTransitions[from] {
		if next == to {
			return true
		}
	}
	return false
}
