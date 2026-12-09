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

// RwaService RWA实物资产凭证业务域：资产登记 → 凭证铸造 → 赎回兑付
type RwaService struct {
	db         *gorm.DB
	ledger     *LedgerService
	settle     *StableSettleService
	gw         *gateway.Gateway
	wo         *WorkOrderService
	client     chain.Client
	chainID    int64
	nftContract string
}

// NewRwaService 构造
func NewRwaService(db *gorm.DB, ledger *LedgerService, settle *StableSettleService, gw *gateway.Gateway,
	wo *WorkOrderService, client chain.Client, chainID int64, nftContract string) *RwaService {
	return &RwaService{db: db, ledger: ledger, settle: settle, gw: gw, wo: wo, client: client,
		chainID: chainID, nftContract: nftContract}
}

// ---- 资产登记 ----

// CreateAsset 运营录入RWA资产（草稿）
func (s *RwaService) CreateAsset(kind, name string, valuation decimal.Decimal, expireTime *time.Time,
	legalFileHash, description string, operatorID int64) (*model.RwaAsset, error) {
	if kind != "BOND" && kind != "REAL_ESTATE" && kind != "ACCOUNT_RECEIVABLE" {
		return nil, e.New(e.CodeParamError, "资产类型仅支持 BOND/REAL_ESTATE/ACCOUNT_RECEIVABLE")
	}
	if !valuation.GreaterThan(zero) {
		return nil, e.New(e.CodeParamError, "资产估值必须大于0")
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

// AuditAsset 风控审核资产登记：DRAFT → RISK_PASS
func (s *RwaService) AuditAsset(assetID, operatorID int64, pass bool, remark string) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		var asset model.RwaAsset
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&asset, "id = ?", assetID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return e.New(e.CodeNotFound, "资产不存在")
			}
			return err
		}
		if asset.Status != model.RwaAssetDraft {
			return e.New(e.CodeStatusInvalid, "资产状态不在审核环节: "+asset.Status)
		}
		if !pass {
			// 拒绝：保持草稿，工单留痕
			_, werr := s.wo.Create(operatorID, CreateParam{
				WorkType:    model.WorkTypeFundDiff,
				BizType:     "RWA_ASSET",
				BizID:       assetID,
				Description: "RWA资产登记审核拒绝: " + asset.AssetNo + " 原因:" + remark,
			})
			return werr
		}
		return tx.Model(&model.RwaAsset{}).Where("id = ?", assetID).
			Updates(map[string]interface{}{"status": model.RwaAssetRiskPass, "update_time": gorm.Expr("now()")}).Error
	})
}

// ListAssets 资产列表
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

// GetAsset 资产详情
func (s *RwaService) GetAsset(id int64) (*model.RwaAsset, error) {
	var a model.RwaAsset
	err := s.db.First(&a, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, e.New(e.CodeNotFound, "资产不存在")
	}
	return &a, err
}

// ---- 凭证发行 ----

// CreateIssue 发起凭证铸造：WAIT_MINT → 广播mint交易
func (s *RwaService) CreateIssue(assetID int64, receiverAddress string, operatorID int64) (*model.RwaTokenIssue, error) {
	if !u.ValidAddress(receiverAddress) {
		return nil, e.New(e.CodeParamError, "接收地址格式不合法")
	}
	var asset model.RwaAsset
	if err := s.db.First(&asset, "id = ?", assetID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, e.New(e.CodeNotFound, "资产不存在")
		}
		return nil, err
	}
	if asset.Status != model.RwaAssetRiskPass {
		return nil, e.New(e.CodeStatusInvalid, "资产未通过风控审核，禁止发行凭证")
	}
	// 一份RWA资产对应唯一ERC721凭证（业务规则5.4）
	var minted int64
	if err := s.db.Model(&model.RwaTokenIssue{}).
		Where("rwa_asset_id = ? AND status = ?", assetID, model.RwaIssueMintSuccess).Count(&minted).Error; err != nil {
		return nil, err
	}
	if minted > 0 {
		return nil, e.New(e.CodeStatusInvalid, "该资产已存在成功铸造的凭证，禁止重复发行")
	}
	// tokenID 生成：资产ID*10^9 + 时间戳尾数，保证唯一可读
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
	// 广播 Mint 交易；失败回调置 MINT_FAIL
	chainTxID, err := s.gw.SubmitRwaMint(issue.ID, issue.ReceiverAddress, tokenID.BigInt())
	if err == nil {
		s.db.Model(&model.RwaTokenIssue{}).Where("id = ?", issue.ID).
			Updates(map[string]interface{}{"chain_tx_id": chainTxID, "update_time": gorm.Expr("now()")})
	} else {
		// Submit 内部已回调 OnMintTxStatus(FAILED)
		var reloaded model.RwaTokenIssue
		s.db.First(&reloaded, "id = ?", issue.ID)
		return &reloaded, nil
	}
	return &issue, nil
}

// OnMintTxStatus Mint交易状态回调
//   CONFIRMED → 凭证入台账（记录持有人）
//   FAILED    → MINT_FAIL + 工单（可重新发起发行）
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
		// 凭证归属入台账：优先匹配用户账户，否则挂 RWA 专户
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
			Remark:      fmt.Sprintf("RWA凭证入账 %s tokenId=%s", issue.IssueNo, issue.TokenID.String()),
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
			Description: fmt.Sprintf("RWA凭证Mint失败(发行单#%d): %s，可重新发起发行", issueID, errMsg),
		})
	}
	return err
}

// resolveHolderAccount 凭证持有人台账账户解析
func (s *RwaService) resolveHolderAccount(tx *gorm.DB, address string) (int64, error) {
	var acc model.Account
	err := tx.Where("account_type = ? AND external_user_id = ?", model.AccountTypeUser, u.NormalizeAddress(address)).First(&acc).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		// 未匹配用户账户：挂RWA资产专户并落工单提示
		var special model.Account
		if err := tx.Where("account_type = ?", model.AccountTypeRwaSpecial).First(&special).Error; err != nil {
			return 0, e.New(e.CodeInternal, "RWA专户不存在")
		}
		_, _ = s.wo.Create(0, CreateParam{
			WorkType:    model.WorkTypeFundDiff,
			BizType:     "RWA_ISSUE",
			Description: fmt.Sprintf("凭证持有人地址 %s 未匹配用户账户，凭证暂挂RWA专户", address),
		})
		return special.ID, nil
	}
	return acc.ID, err
}

// ListIssues 发行单列表
func (s *RwaService) ListIssues(pageNum, pageSize int) (int64, []model.RwaTokenIssue, error) {
	var total int64
	if err := s.db.Model(&model.RwaTokenIssue{}).Count(&total).Error; err != nil {
		return 0, nil, err
	}
	var list []model.RwaTokenIssue
	err := s.db.Order("id DESC").Offset((pageNum - 1) * pageSize).Limit(pageSize).Find(&list).Error
	return total, list, err
}

// ---- 赎回兑付 ----

// ApplyRedeem 凭证持有人提交赎回兑付申请：校验链上凭证所有权
func (s *RwaService) ApplyRedeem(assetID int64, tokenID decimal.Decimal, receiverAddress string) (*model.RwaRedeemApply, error) {
	if !u.ValidAddress(receiverAddress) {
		return nil, e.New(e.CodeParamError, "收款地址格式不合法")
	}
	var asset model.RwaAsset
	if err := s.db.First(&asset, "id = ?", assetID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, e.New(e.CodeNotFound, "资产不存在")
		}
		return nil, err
	}
	// 链上凭证所有权校验（5.3.2 步骤1）
	owner, err := s.client.NFTOwnerOf(context.Background(), s.nftContract, tokenID.BigInt())
	if err != nil {
		return nil, e.New(e.CodeChainError, "链上查询凭证所有权失败: "+err.Error())
	}
	if owner != u.NormalizeAddress(receiverAddress) {
		return nil, e.New(e.CodeRiskRejected, fmt.Sprintf("链上凭证持有人 %s 与收款地址不匹配", owner))
	}
	apply := model.RwaRedeemApply{
		ApplyNo:         u.GenOrderNo(u.PrefixRwaRedeem),
		RwaAssetID:      assetID,
		TokenID:         tokenID,
		ReceiverAddress: u.NormalizeAddress(receiverAddress),
		RedeemAmount:    asset.Valuation, // 兑付金额=资产估值（以稳定币结算）
		Status:          model.RwaRedeemWaitAudit,
	}
	if err := s.db.Create(&apply).Error; err != nil {
		return nil, err
	}
	return &apply, nil
}

// AuditRedeem 风控审核兑付申请：通过则生成稳定币结算申请单
func (s *RwaService) AuditRedeem(redeemID, operatorID int64, pass bool, remark string) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		var apply model.RwaRedeemApply
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&apply, "id = ?", redeemID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return e.New(e.CodeNotFound, "赎回申请不存在")
			}
			return err
		}
		if apply.Status != model.RwaRedeemWaitAudit {
			return e.New(e.CodeStatusInvalid, "兑付申请状态不在审核环节: "+apply.Status)
		}
		if !pass {
			// 拒绝：保持待审核，工单留痕
			_, werr := s.wo.Create(operatorID, CreateParam{
				WorkType:    model.WorkTypeRwaRedeemFail,
				BizType:     "RWA_REDEEM",
				BizID:       redeemID,
				Description: "RWA兑付审核拒绝: " + apply.ApplyNo + " 原因:" + remark,
			})
			return werr
		}
		// 审核通过：生成稳定币结算申请单（资金兑付由结算域处理）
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
				"status":          model.RwaRedeemAuditPass,
				"stable_settle_id": settleOrder.ID,
				"operator_audit":  operatorID,
				"update_time":     gorm.Expr("now()"),
			}).Error
	})
}

// OnSettleTxStatus 结算交易状态回调（驱动赎回兑付流程）
//   CONFIRMED → 赎回单 TRANSFER_SUCCESS → 发起链上销毁凭证
//   FAILED    → 赎回单 TRANSFER_FAIL + 兑付异常工单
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
	// 兑付资金转账成功：链上销毁该ERC721凭证（5.3.2 步骤5）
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
			Description: fmt.Sprintf("兑付资金已转账(%s)，但凭证销毁广播失败: %s，请人工处理", settle.SettleNo, berr.Error()),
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
			Description: fmt.Sprintf("RWA兑付稳定币转账失败(结算单%s): %s", settle.SettleNo, errMsg),
		})
	}
	return err
}

// OnBurnTxStatus 凭证销毁交易回调：
//   CONFIRMED → 台账扣减凭证（资产兑付结清）
//   FAILED    → 资金已付凭证未销毁，落严重异常工单
func (s *RwaService) OnBurnTxStatus(redeemID int64, status, errMsg string) {
	switch status {
	case model.TxStatusConfirmed:
		_ = s.onBurnConfirmed(redeemID)
	case model.TxStatusFailed:
		_, _ = s.wo.Create(0, CreateParam{
			WorkType:    model.WorkTypeRwaRedeemFail,
			BizType:     "RWA_REDEEM",
			BizID:       redeemID,
			Description: fmt.Sprintf("凭证销毁链上失败(赎回单#%d): %s，资金已兑付，请人工核查", redeemID, errMsg),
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
		// 台账扣减凭证份额（资产已兑付结清）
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
			Remark:      fmt.Sprintf("RWA凭证销毁结清 %s tokenId=%s", apply.ApplyNo, apply.TokenID.String()),
		}); err != nil {
			return err
		}
		return nil // 赎回单保持 TRANSFER_SUCCESS（兑付完成）
	})
}

// ListRedeems 兑付申请列表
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

// GetRedeem 兑付申请详情
func (s *RwaService) GetRedeem(id int64) (*model.RwaRedeemApply, error) {
	var a model.RwaRedeemApply
	err := s.db.First(&a, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, e.New(e.CodeNotFound, "赎回申请不存在")
	}
	return &a, err
}
