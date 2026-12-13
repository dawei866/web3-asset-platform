package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"web3-asset-platform/internal/chain"
	"web3-asset-platform/internal/gateway"
	"web3-asset-platform/internal/model"
	"web3-asset-platform/internal/pkg/e"
	"web3-asset-platform/internal/pkg/u"
)

// RwaService handles the RWA real-world asset certificate domain: asset registration → certificate minting → redemption payout
type RwaService struct {
	db          *gorm.DB
	ledger      *LedgerService
	settle      *StableSettleService
	gw          *gateway.Gateway
	wo          *WorkOrderService
	client      chain.Client
	chainID     int64
	nftContract string
}

// NewRwaService constructs the service
func NewRwaService(db *gorm.DB, ledger *LedgerService, settle *StableSettleService, gw *gateway.Gateway,
	wo *WorkOrderService, client chain.Client, chainID int64, nftContract string) *RwaService {
	return &RwaService{db: db, ledger: ledger, settle: settle, gw: gw, wo: wo, client: client,
		chainID: chainID, nftContract: nftContract}
}

// ---- Asset registration ----

// CreateAsset records an RWA asset (draft) created by operations
func (s *RwaService) CreateAsset(kind, name string, valuation decimal.Decimal, expireTime *time.Time,
	legalFileHash, description string, operatorID int64) (*model.RwaAsset, error) {
	if kind != "BOND" && kind != "REAL_ESTATE" && kind != "ACCOUNT_RECEIVABLE" {
		return nil, e.New(e.CodeParamError, "asset kind must be BOND/REAL_ESTATE/ACCOUNT_RECEIVABLE")
	}
	if !valuation.GreaterThan(zero) {
		return nil, e.New(e.CodeParamError, "asset valuation must be greater than 0")
	}
	asset := model.RwaAsset{
		AssetNo:       u.GenOrderNo(u.PrefixRwaAsset),
		AssetKind:     kind,
		AssetName:     name,
		Valuation:     valuation,
		ExpireTime:    expireTime,
		LegalFileHash: legalFileHash,
		Description:   description,
		Status:        model.RwaAssetDraft,
		OperatorID:    operatorID,
	}
	if err := s.db.Create(&asset).Error; err != nil {
		return nil, err
	}
	return &asset, nil
}

// AuditAsset performs risk review of asset registration: DRAFT → RISK_PASS
func (s *RwaService) AuditAsset(assetID, operatorID int64, pass bool, remark string) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		var asset model.RwaAsset
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&asset, "id = ?", assetID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return e.New(e.CodeNotFound, "asset not found")
			}
			return err
		}
		if asset.Status != model.RwaAssetDraft {
			return e.New(e.CodeStatusInvalid, "asset status is not in the audit stage: "+asset.Status)
		}
		if !pass {
			// Rejected: keep the draft and record a work order for the audit trail
			_, werr := s.wo.Create(operatorID, CreateParam{
				WorkType:    model.WorkTypeFundDiff,
				BizType:     "RWA_ASSET",
				BizID:       assetID,
				Description: "RWA asset registration rejected: " + asset.AssetNo + " reason: " + remark,
			})
			return werr
		}
		return tx.Model(&model.RwaAsset{}).Where("id = ?", assetID).
			Updates(map[string]interface{}{"status": model.RwaAssetRiskPass, "update_time": gorm.Expr("now()")}).Error
	})
}

// ListAssets returns assets with pagination
func (s *RwaService) ListAssets(status string, pageNum, pageSize int) (int64, []model.RwaAsset, error) {
	q := s.db.Model(&model.RwaAsset{})
	if status != "" {
		q = q.Where("status = ?", status)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return 0, nil, err
	}
	var list []model.RwaAsset
	err := q.Order("id DESC").Offset((pageNum - 1) * pageSize).Limit(pageSize).Find(&list).Error
	return total, list, err
}

// GetAsset returns asset details
func (s *RwaService) GetAsset(id int64) (*model.RwaAsset, error) {
	var a model.RwaAsset
	err := s.db.First(&a, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, e.New(e.CodeNotFound, "asset not found")
	}
	return &a, err
}

// ---- Certificate issuance ----

// CreateIssue initiates certificate minting: WAIT_MINT → broadcasts the mint transaction
func (s *RwaService) CreateIssue(assetID int64, receiverAddress string, operatorID int64) (*model.RwaTokenIssue, error) {
	if !u.ValidAddress(receiverAddress) {
		return nil, e.New(e.CodeParamError, "receiver address format is invalid")
	}
	var asset model.RwaAsset
	if err := s.db.First(&asset, "id = ?", assetID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, e.New(e.CodeNotFound, "asset not found")
		}
		return nil, err
	}
	if asset.Status != model.RwaAssetRiskPass {
		return nil, e.New(e.CodeStatusInvalid, "asset has not passed risk review, certificate issuance is forbidden")
	}
	// One RWA asset maps to a unique ERC721 certificate (business rule 5.4)
	var minted int64
	if err := s.db.Model(&model.RwaTokenIssue{}).
		Where("rwa_asset_id = ? AND status = ?", assetID, model.RwaIssueMintSuccess).Count(&minted).Error; err != nil {
		return nil, err
	}
	if minted > 0 {
		return nil, e.New(e.CodeStatusInvalid, "a successfully minted certificate already exists for this asset, duplicate issuance is forbidden")
	}
	// tokenID generation: asset ID*10^9 + timestamp suffix, unique and readable
	tokenID := decimal.NewFromInt(assetID*1000000000 + time.Now().Unix()%100000000)
	issue := model.RwaTokenIssue{
		IssueNo:         u.GenOrderNo(u.PrefixRwaIssue),
		RwaAssetID:      assetID,
		ChainID:         s.chainID,
		TokenID:         &tokenID,
		ReceiverAddress: u.NormalizeAddress(receiverAddress),
		Status:          model.RwaIssueWaitMint,
	}
	if err := s.db.Create(&issue).Error; err != nil {
		return nil, err
	}
	// Broadcast the Mint transaction; the failure callback sets MINT_FAIL
	chainTxID, err := s.gw.SubmitRwaMint(issue.ID, issue.ReceiverAddress, tokenID.BigInt())
	if err == nil {
		s.db.Model(&model.RwaTokenIssue{}).Where("id = ?", issue.ID).
			Updates(map[string]interface{}{"chain_tx_id": chainTxID, "update_time": gorm.Expr("now()")})
	} else {
		// Submit has already invoked the OnMintTxStatus(FAILED) callback internally
		var reloaded model.RwaTokenIssue
		s.db.First(&reloaded, "id = ?", issue.ID)
		return &reloaded, nil
	}
	return &issue, nil
}

// OnMintTxStatus handles mint transaction status callbacks
//
//	CONFIRMED → credit the certificate to the ledger (record the holder)
//	FAILED    → MINT_FAIL + work order (issuance can be re-initiated)
func (s *RwaService) OnMintTxStatus(issueID int64, status, errMsg string) {
	switch status {
	case model.TxStatusConfirmed:
		_ = s.onMintConfirmed(issueID)
	case model.TxStatusFailed:
		_ = s.onMintFailed(issueID, errMsg)
	}
}

func (s *RwaService) onMintConfirmed(issueID int64) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		var issue model.RwaTokenIssue
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&issue, "id = ?", issueID).Error; err != nil {
			return err
		}
		if issue.Status != model.RwaIssueWaitMint {
			return nil
		}
		// Credit the certificate ownership to the ledger: match a user account first, otherwise hold it under the RWA special account
		holderID, err := s.resolveHolderAccount(tx, issue.ReceiverAddress)
		if err != nil {
			return err
		}
		if err := s.ledger.Credit(tx, FlowParam{
			AccountID:   holderID,
			AssetSymbol: model.AssetRwaNft,
			Amount:      decimal.NewFromInt(1),
			FlowType:    model.FlowTypeRwaMint,
			BizType:     "RWA_ISSUE",
			BizID:       issue.ID,
			Remark:      fmt.Sprintf("RWA certificate credited %s tokenId=%s", issue.IssueNo, issue.TokenID.String()),
		}); err != nil {
			return err
		}
		return tx.Model(&model.RwaTokenIssue{}).Where("id = ?", issueID).
			Updates(map[string]interface{}{"status": model.RwaIssueMintSuccess, "update_time": gorm.Expr("now()")}).Error
	})
}

func (s *RwaService) onMintFailed(issueID int64, errMsg string) error {
	err := s.db.Model(&model.RwaTokenIssue{}).Where("id = ? AND status = ?", issueID, model.RwaIssueWaitMint).
		Updates(map[string]interface{}{"status": model.RwaIssueMintFail, "update_time": gorm.Expr("now()")}).Error
	if err == nil {
		_, _ = s.wo.Create(0, CreateParam{
			WorkType:    model.WorkTypeRwaRedeemFail,
			BizType:     "RWA_ISSUE",
			BizID:       issueID,
			Description: fmt.Sprintf("RWA certificate mint failed (issue order #%d): %s, issuance can be re-initiated", issueID, errMsg),
		})
	}
	return err
}

// resolveHolderAccount resolves the ledger account of the certificate holder
func (s *RwaService) resolveHolderAccount(tx *gorm.DB, address string) (int64, error) {
	var acc model.Account
	err := tx.Where("account_type = ? AND external_user_id = ?", model.AccountTypeUser, u.NormalizeAddress(address)).First(&acc).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		// No matching user account: hold under the RWA asset special account and create a work order notice
		var special model.Account
		if err := tx.Where("account_type = ?", model.AccountTypeRwaSpecial).First(&special).Error; err != nil {
			return 0, e.New(e.CodeInternal, "RWA special account not found")
		}
		_, _ = s.wo.Create(0, CreateParam{
			WorkType:    model.WorkTypeFundDiff,
			BizType:     "RWA_ISSUE",
			Description: fmt.Sprintf("Certificate holder address %s matched no user account, certificate held under the RWA special account for now", address),
		})
		return special.ID, nil
	}
	return acc.ID, err
}

// ListIssues returns issue orders with pagination
func (s *RwaService) ListIssues(pageNum, pageSize int) (int64, []model.RwaTokenIssue, error) {
	var total int64
	if err := s.db.Model(&model.RwaTokenIssue{}).Count(&total).Error; err != nil {
		return 0, nil, err
	}
	var list []model.RwaTokenIssue
	err := s.db.Order("id DESC").Offset((pageNum - 1) * pageSize).Limit(pageSize).Find(&list).Error
	return total, list, err
}

// ---- Redemption payout ----

// ApplyRedeem submits a redemption payout application by the certificate holder: verifies on-chain certificate ownership
func (s *RwaService) ApplyRedeem(assetID int64, tokenID decimal.Decimal, receiverAddress string) (*model.RwaRedeemApply, error) {
	if !u.ValidAddress(receiverAddress) {
		return nil, e.New(e.CodeParamError, "payee address format is invalid")
	}
	var asset model.RwaAsset
	if err := s.db.First(&asset, "id = ?", assetID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, e.New(e.CodeNotFound, "asset not found")
		}
		return nil, err
	}
	// On-chain certificate ownership check (5.3.2 step 1)
	owner, err := s.client.NFTOwnerOf(context.Background(), s.nftContract, tokenID.BigInt())
	if err != nil {
		return nil, e.New(e.CodeChainError, "failed to query on-chain certificate ownership: "+err.Error())
	}
	if owner != u.NormalizeAddress(receiverAddress) {
		return nil, e.New(e.CodeRiskRejected, fmt.Sprintf("on-chain certificate holder %s does not match the payee address", owner))
	}
	apply := model.RwaRedeemApply{
		ApplyNo:         u.GenOrderNo(u.PrefixRwaRedeem),
		RwaAssetID:      assetID,
		TokenID:         tokenID,
		ReceiverAddress: u.NormalizeAddress(receiverAddress),
		RedeemAmount:    asset.Valuation, // payout amount = asset valuation (settled in stablecoin)
		Status:          model.RwaRedeemWaitAudit,
	}
	if err := s.db.Create(&apply).Error; err != nil {
		return nil, err
	}
	return &apply, nil
}

// AuditRedeem performs risk review of the payout application: on approval it creates a stablecoin settlement order
func (s *RwaService) AuditRedeem(redeemID, operatorID int64, pass bool, remark string) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		var apply model.RwaRedeemApply
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&apply, "id = ?", redeemID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return e.New(e.CodeNotFound, "redemption application not found")
			}
			return err
		}
		if apply.Status != model.RwaRedeemWaitAudit {
			return e.New(e.CodeStatusInvalid, "payout application status is not in the audit stage: "+apply.Status)
		}
		if !pass {
			// Rejected: keep pending audit and record a work order for the audit trail
			_, werr := s.wo.Create(operatorID, CreateParam{
				WorkType:    model.WorkTypeRwaRedeemFail,
				BizType:     "RWA_REDEEM",
				BizID:       redeemID,
				Description: "RWA payout audit rejected: " + apply.ApplyNo + " reason: " + remark,
			})
			return werr
		}
		// Approved: create a stablecoin settlement order (fund payout is handled by the settlement domain)
		settleOrder := model.StablecoinSettleOrder{
			SettleNo:        u.GenOrderNo(u.PrefixSettle),
			BizType:         "RWA_REDEEM",
			BizID:           apply.ID,
			ChainID:         s.chainID,
			AssetSymbol:     model.AssetUSDC,
			Amount:          apply.RedeemAmount,
			ReceiverAddress: apply.ReceiverAddress,
			Status:          model.SettleWaitAudit,
		}
		if err := tx.Create(&settleOrder).Error; err != nil {
			return err
		}
		return tx.Model(&model.RwaRedeemApply{}).Where("id = ?", redeemID).
			Updates(map[string]interface{}{
				"status":           model.RwaRedeemAuditPass,
				"stable_settle_id": settleOrder.ID,
				"operator_audit":   operatorID,
				"update_time":      gorm.Expr("now()"),
			}).Error
	})
}

// OnSettleTxStatus handles settlement transaction status callbacks (drives the redemption payout flow)
//
//	CONFIRMED → redemption order TRANSFER_SUCCESS → initiate on-chain certificate burn
//	FAILED    → redemption order TRANSFER_FAIL + payout anomaly work order
func (s *RwaService) OnSettleTxStatus(settleID int64, status, errMsg string) {
	var settle model.StablecoinSettleOrder
	if err := s.db.First(&settle, "id = ?", settleID).Error; err != nil || settle.BizType != "RWA_REDEEM" {
		return
	}
	switch status {
	case model.TxStatusConfirmed:
		_ = s.onSettleSuccess(settle)
	case model.TxStatusFailed:
		_ = s.onSettleFailed(settle, errMsg)
	}
}

func (s *RwaService) onSettleSuccess(settle model.StablecoinSettleOrder) error {
	err := s.db.Transaction(func(tx *gorm.DB) error {
		var apply model.RwaRedeemApply
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&apply, "id = ?", settle.BizID).Error; err != nil {
			return err
		}
		if apply.Status != model.RwaRedeemAuditPass {
			return nil
		}
		return tx.Model(&model.RwaRedeemApply{}).Where("id = ?", apply.ID).
			Updates(map[string]interface{}{"status": model.RwaRedeemTransferSuccess, "update_time": gorm.Expr("now()")}).Error
	})
	if err != nil {
		return err
	}
	// Payout funds transferred successfully: burn the ERC721 certificate on-chain (5.3.2 step 5)
	var apply model.RwaRedeemApply
	if err := s.db.First(&apply, "id = ?", settle.BizID).Error; err != nil {
		return err
	}
	_, berr := s.gw.SubmitRwaBurn(apply.ID, apply.TokenID.BigInt())
	if berr != nil {
		_, _ = s.wo.Create(0, CreateParam{
			WorkType:    model.WorkTypeRwaRedeemFail,
			BizType:     "RWA_REDEEM",
			BizID:       apply.ID,
			Description: fmt.Sprintf("Payout funds transferred (%s), but certificate burn broadcast failed: %s, manual handling required", settle.SettleNo, berr.Error()),
		})
	}
	return nil
}

func (s *RwaService) onSettleFailed(settle model.StablecoinSettleOrder, errMsg string) error {
	err := s.db.Model(&model.RwaRedeemApply{}).
		Where("id = ? AND status = ?", settle.BizID, model.RwaRedeemAuditPass).
		Updates(map[string]interface{}{"status": model.RwaRedeemTransferFail, "update_time": gorm.Expr("now()")}).Error
	if err == nil {
		_, _ = s.wo.Create(0, CreateParam{
			WorkType:    model.WorkTypeRwaRedeemFail,
			BizType:     "RWA_REDEEM",
			BizID:       settle.BizID,
			Description: fmt.Sprintf("RWA payout stablecoin transfer failed (settlement order %s): %s", settle.SettleNo, errMsg),
		})
	}
	return err
}

// OnBurnTxStatus handles certificate burn transaction callbacks:
//
//	CONFIRMED → debit the certificate from the ledger (asset payout settled)
//	FAILED    → funds paid but certificate not burned, create a critical anomaly work order
func (s *RwaService) OnBurnTxStatus(redeemID int64, status, errMsg string) {
	switch status {
	case model.TxStatusConfirmed:
		_ = s.onBurnConfirmed(redeemID)
	case model.TxStatusFailed:
		_, _ = s.wo.Create(0, CreateParam{
			WorkType:    model.WorkTypeRwaRedeemFail,
			BizType:     "RWA_REDEEM",
			BizID:       redeemID,
			Description: fmt.Sprintf("Certificate burn failed on-chain (redemption order #%d): %s, funds already paid, manual review required", redeemID, errMsg),
		})
	}
}

func (s *RwaService) onBurnConfirmed(redeemID int64) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		var apply model.RwaRedeemApply
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&apply, "id = ?", redeemID).Error; err != nil {
			return err
		}
		if apply.Status != model.RwaRedeemTransferSuccess {
			return nil
		}
		// Debit the certificate share from the ledger (asset payout settled)
		holderID, err := s.resolveHolderAccount(tx, apply.ReceiverAddress)
		if err != nil {
			return err
		}
		if err := s.ledger.Debit(tx, FlowParam{
			AccountID:   holderID,
			AssetSymbol: model.AssetRwaNft,
			Amount:      decimal.NewFromInt(1),
			FlowType:    model.FlowTypeRwaBurn,
			BizType:     "RWA_REDEEM",
			BizID:       apply.ID,
			Remark:      fmt.Sprintf("RWA certificate burned and settled %s tokenId=%s", apply.ApplyNo, apply.TokenID.String()),
		}); err != nil {
			return err
		}
		return nil // keep the redemption order as TRANSFER_SUCCESS (payout completed)
	})
}

// ListRedeems returns payout applications with pagination
func (s *RwaService) ListRedeems(status string, pageNum, pageSize int) (int64, []model.RwaRedeemApply, error) {
	q := s.db.Model(&model.RwaRedeemApply{})
	if status != "" {
		q = q.Where("status = ?", status)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return 0, nil, err
	}
	var list []model.RwaRedeemApply
	err := q.Order("id DESC").Offset((pageNum - 1) * pageSize).Limit(pageSize).Find(&list).Error
	return total, list, err
}

// GetRedeem returns payout application details
func (s *RwaService) GetRedeem(id int64) (*model.RwaRedeemApply, error) {
	var a model.RwaRedeemApply
	err := s.db.First(&a, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, e.New(e.CodeNotFound, "redemption application not found")
	}
	return &a, err
}
