package model

import (
	"time"

	"github.com/shopspring/decimal"
)

// ---- RWA资产登记状态 ----
const (
	RwaAssetDraft    = "DRAFT"     // 待风控审核
	RwaAssetRiskPass = "RISK_PASS" // 风控通过（可发行）
)

// ---- RWA凭证发行状态 ----
const (
	RwaIssueWaitMint    = "WAIT_MINT"    // 待链上铸造
	RwaIssueMintSuccess = "MINT_SUCCESS" // 铸造成功（终态）
	RwaIssueMintFail    = "MINT_FAIL"    // 铸造失败（可重新发行）
)

// ---- RWA赎回兑付状态 ----
const (
	RwaRedeemWaitAudit       = "WAIT_AUDIT"       // 待审核
	RwaRedeemAuditPass       = "AUDIT_PASS"       // 审核通过（结算单已生成）
	RwaRedeemTransferSuccess = "TRANSFER_SUCCESS" // 稳定币兑付到账
	RwaRedeemTransferFail    = "TRANSFER_FAIL"    // 兑付失败
)

// RwaAsset RWA资产登记单表 t_rwa_asset
type RwaAsset struct {
	ID            int64           `json:"id" gorm:"primaryKey"`
	AssetNo       string          `json:"asset_no"`
	AssetKind     string          `json:"asset_kind"` // BOND/REAL_ESTATE/ACCOUNT_RECEIVABLE
	AssetName     string          `json:"asset_name"`
	Valuation     decimal.Decimal `json:"valuation"`
	ExpireTime    *time.Time      `json:"expire_time"`
	LegalFileHash string          `json:"legal_file_hash"`
	Description   string          `json:"description"`
	Status        string          `json:"status"`
	OperatorID    int64           `json:"operator_id"`
	CreateTime    time.Time       `gorm:"autoCreateTime" json:"create_time"`
	UpdateTime    time.Time       `gorm:"autoUpdateTime" json:"update_time"`
}

func (RwaAsset) TableName() string { return "t_rwa_asset" }

// RwaTokenIssue RWA凭证发行单表 t_rwa_token_issue
type RwaTokenIssue struct {
	ID              int64           `json:"id" gorm:"primaryKey"`
	IssueNo         string          `json:"issue_no"`
	RwaAssetID      int64           `json:"rwa_asset_id"`
	ChainID         int64           `json:"chain_id"`
	TokenID         *decimal.Decimal `json:"token_id"` // ERC721 tokenId（铸造前为空）
	ReceiverAddress string          `json:"receiver_address"`
	Status          string          `json:"status"`
	ChainTxID       *int64          `json:"chain_tx_id"`
	CreateTime      time.Time       `gorm:"autoCreateTime" json:"create_time"`
	UpdateTime      time.Time       `gorm:"autoUpdateTime" json:"update_time"`
}

func (RwaTokenIssue) TableName() string { return "t_rwa_token_issue" }

// RwaRedeemApply RWA赎回兑付申请表 t_rwa_redeem_apply
type RwaRedeemApply struct {
	ID              int64           `json:"id" gorm:"primaryKey"`
	ApplyNo         string          `json:"apply_no"`
	RwaAssetID      int64           `json:"rwa_asset_id"`
	TokenID         decimal.Decimal `json:"token_id"`
	ReceiverAddress string          `json:"receiver_address"`
	RedeemAmount    decimal.Decimal `json:"redeem_amount"` // 稳定币兑付金额
	Status          string          `json:"status"`
	StableSettleID  *int64          `json:"stable_settle_id"` // 关联稳定币结算单id
	OperatorAudit   int64           `json:"operator_audit"`
	CreateTime      time.Time       `gorm:"autoCreateTime" json:"create_time"`
	UpdateTime      time.Time       `gorm:"autoUpdateTime" json:"update_time"`
}

func (RwaRedeemApply) TableName() string { return "t_rwa_redeem_apply" }
