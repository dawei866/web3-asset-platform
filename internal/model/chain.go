package model

import (
	"time"

	"github.com/shopspring/decimal"
)

// ---- chain event statuses ----
const (
	EventStatusPending   = "PENDING"   // persisted, awaiting processing
	EventStatusProcessed = "PROCESSED" // consumed by business
	EventStatusDiscarded = "DISCARDED" // discarded after failing validation
	EventStatusRollback  = "ROLLBACK"  // reverted by a chain reorg
)

// ---- transaction gateway state machine ----
const (
	TxStatusBroadcasted    = "BROADCASTED"     // broadcast, awaiting mining
	TxStatusConfirmed      = "CONFIRMED"       // confirmation threshold reached (safe to credit)
	TxStatusFinal          = "FINAL"           // final and irreversible
	TxStatusFailed         = "FAILED"          // broadcast failure / on-chain revert
	TxStatusPendingTimeout = "PENDING_TIMEOUT" // unmined for too long, escalated to manual handling
)

// ---- broadcast transaction business types ----
const (
	BizTypeWithdraw       = "CEX_WITHDRAW"    // withdrawal on-chain
	BizTypeStableTransfer = "STABLE_TRANSFER" // stablecoin settlement transfer
	BizTypeRwaMint        = "RWA_MINT"        // RWA certificate minting
	BizTypeRwaBurn        = "RWA_BURN"        // RWA certificate burning
)

// ChainSyncPoint is the block sync checkpoint t_chain_sync_point (resumable runs).
type ChainSyncPoint struct {
	ID              int64     `json:"id" gorm:"primaryKey"`
	ChainID         int64     `json:"chain_id"`
	ContractAddress string    `json:"contract_address"`
	LastSyncedBlock int64     `json:"last_synced_block"`
	CreateTime      time.Time `gorm:"autoCreateTime" json:"create_time"`
	UpdateTime      time.Time `gorm:"autoUpdateTime" json:"update_time"`
}

func (ChainSyncPoint) TableName() string { return "t_chain_sync_point" }

// ChainEventRaw is the raw chain event log t_chain_event_raw ((tx_hash,log_index) unique idempotency).
type ChainEventRaw struct {
	ID              int64     `json:"id" gorm:"primaryKey"`
	ChainID         int64     `json:"chain_id"`
	BlockNumber     int64     `json:"block_number"`
	BlockHash       string    `json:"block_hash"`
	TxHash          string    `json:"tx_hash"`
	LogIndex        int64     `json:"log_index"`
	ContractAddress string    `json:"contract_address"`
	Topic0          string    `json:"topic0"`
	EventData       string    `json:"event_data"`
	Status          string    `json:"status"`
	CreateTime      time.Time `gorm:"autoCreateTime" json:"create_time"`
}

func (ChainEventRaw) TableName() string { return "t_chain_event_raw" }

// ChainBroadcastTx is the chain broadcast transaction state machine t_chain_broadcast_tx.
type ChainBroadcastTx struct {
	ID          int64           `json:"id" gorm:"primaryKey"`
	BizType     string          `json:"biz_type"`
	BizID       int64           `json:"biz_id"`
	ChainID     int64           `json:"chain_id"`
	FromAddress string          `json:"from_address"`
	ToAddress   string          `json:"to_address"`
	Nonce       int64           `json:"nonce"`
	GasLimit    int64           `json:"gas_limit"`
	GasPrice    decimal.Decimal `json:"gas_price"`
	TxHash      string          `json:"tx_hash"`
	TxStatus    string          `json:"tx_status"`
	RawInput    string          `json:"raw_input"`
	ErrorMsg    string          `json:"error_msg"`
	CreateTime  time.Time       `gorm:"autoCreateTime" json:"create_time"`
	UpdateTime  time.Time       `gorm:"autoUpdateTime" json:"update_time"`
}

func (ChainBroadcastTx) TableName() string { return "t_chain_broadcast_tx" }
