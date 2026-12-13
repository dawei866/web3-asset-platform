package model

import (
	"time"

	"github.com/shopspring/decimal"
)

// ---- RWA asset registration statuses ----
const (
	RwaAssetDraft    = "DRAFT"     // awaiting risk review
	RwaAssetRiskPass = "RISK_PASS" // risk review passed (ready to issue)
)

// ---- RWA certificate issuance statuses ----
const (
	RwaIssueWaitMint    = "WAIT_MINT"    // awaiting on-chain minting
	RwaIssueMintSuccess = "MINT_SUCCESS" // minting succeeded (terminal)
	RwaIssueMintFail    = "MINT_FAIL"    // minting failed (may reissue)
)

// ---- RWA redemption/payout statuses ----
const (
	RwaRedeemWaitAudit       = "WAIT_AUDIT"       // awaiting review
	RwaRedeemAuditPass       = "AUDIT_PASS"       // review passed (settlement order generated)
	RwaRedeemTransferSuccess = "TRANSFER_SUCCESS" // stablecoin payout received
	RwaRedeemTransferFail    = "TRANSFER_FAIL"    // payout failed
)

// RwaAsset is the RWA asset registration table t_rwa_asset.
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

// RwaTokenIssue is the RWA certificate issuance table t_rwa_token_issue.
type RwaTokenIssue struct {
	ID              int64            `json:"id" gorm:"primaryKey"`
	IssueNo         string           `json:"issue_no"`
	RwaAssetID      int64            `json:"rwa_asset_id"`
	ChainID         int64            `json:"chain_id"`
	TokenID         *decimal.Decimal `json:"token_id"` // ERC721 tokenId (nil before minting)
	ReceiverAddress string           `json:"receiver_address"`
	Status          string           `json:"status"`
	ChainTxID       *int64           `json:"chain_tx_id"`
	CreateTime      time.Time        `gorm:"autoCreateTime" json:"create_time"`
	UpdateTime      time.Time        `gorm:"autoUpdateTime" json:"update_time"`
}

func (RwaTokenIssue) TableName() string { return "t_rwa_token_issue" }

// RwaRedeemApply is the RWA redemption/payout request table t_rwa_redeem_apply.
type RwaRedeemApply struct {
	ID              int64           `json:"id" gorm:"primaryKey"`
	ApplyNo         string          `json:"apply_no"`
	RwaAssetID      int64           `json:"rwa_asset_id"`
	TokenID         decimal.Decimal `json:"token_id"`
	ReceiverAddress string          `json:"receiver_address"`
	RedeemAmount    decimal.Decimal `json:"redeem_amount"` // stablecoin payout amount
	Status          string          `json:"status"`
	StableSettleID  *int64          `json:"stable_settle_id"` // linked stablecoin settlement order id
	OperatorAudit   int64           `json:"operator_audit"`
	CreateTime      time.Time       `gorm:"autoCreateTime" json:"create_time"`
	UpdateTime      time.Time       `gorm:"autoUpdateTime" json:"update_time"`
}

func (RwaRedeemApply) TableName() string { return "t_rwa_redeem_apply" }
