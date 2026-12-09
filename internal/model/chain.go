package model

import (
	"time"

	"github.com/shopspring/decimal"
)

// ---- 链事件状态 ----
const (
	EventStatusPending   = "PENDING"   // 已入库待处理
	EventStatusProcessed = "PROCESSED" // 业务已消费
	EventStatusDiscarded = "DISCARDED" // 校验不通过丢弃
	EventStatusRollback  = "ROLLBACK"  // 已被链重组回滚
)

// ---- 交易网关状态机 ----
const (
	TxStatusBroadcasted    = "BROADCASTED"     // 已广播待打包
	TxStatusConfirmed      = "CONFIRMED"       // 确认数达标（业务可入账）
	TxStatusFinal          = "FINAL"           // 最终不可逆
	TxStatusFailed         = "FAILED"          // 广播失败/链上revert
	TxStatusPendingTimeout = "PENDING_TIMEOUT" // 长时间未打包，转人工
)

// ---- 广播交易业务类型 ----
const (
	BizTypeWithdraw       = "CEX_WITHDRAW"   // 提现上链
	BizTypeStableTransfer = "STABLE_TRANSFER" // 稳定币结算转账
	BizTypeRwaMint        = "RWA_MINT"       // RWA凭证铸造
	BizTypeRwaBurn        = "RWA_BURN"       // RWA凭证销毁
)

// ChainSyncPoint 区块同步位点 t_chain_sync_point（断点续跑）
type ChainSyncPoint struct {
	ID              int64     `json:"id" gorm:"primaryKey"`
	ChainID         int64     `json:"chain_id"`
	ContractAddress string    `json:"contract_address"`
	LastSyncedBlock int64     `json:"last_synced_block"`
	CreateTime      time.Time `gorm:"autoCreateTime" json:"create_time"`
	UpdateTime      time.Time `gorm:"autoUpdateTime" json:"update_time"`
}

func (ChainSyncPoint) TableName() string { return "t_chain_sync_point" }

// ChainEventRaw 链原始事件日志 t_chain_event_raw（(tx_hash,log_index) 唯一幂等）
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

// ChainBroadcastTx 链广播交易状态机 t_chain_broadcast_tx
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
