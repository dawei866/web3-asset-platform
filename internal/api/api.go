// Package api REST API layer: parameter validation, service invocation, unified responses
package api

import (
	"errors"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"

	"web3-asset-platform/internal/chain"
	"web3-asset-platform/internal/config"
	"web3-asset-platform/internal/middleware"
	"web3-asset-platform/internal/model"
	"web3-asset-platform/internal/pkg/e"
	"web3-asset-platform/internal/pkg/resp"
	"web3-asset-platform/internal/pkg/sysconf"
	"web3-asset-platform/internal/service"
)

// API holds handler dependencies (dependency injection)
type API struct {
	cfg      *config.Config
	db       *gorm.DB
	sys      *sysconf.Store
	auth     *service.AuthService
	risk     *service.RiskService
	recharge *service.RechargeService
	withdraw *service.WithdrawService
	rwa      *service.RwaService
	settle   *service.StableSettleService
	check    *service.CheckService
	wo       *service.WorkOrderService
	ledger   *service.LedgerService
	mock     chain.MockController
}

// New constructs the API handler container
func New(cfg *config.Config, db *gorm.DB, sys *sysconf.Store, auth *service.AuthService, risk *service.RiskService,
	recharge *service.RechargeService, withdraw *service.WithdrawService, rwa *service.RwaService,
	settle *service.StableSettleService, check *service.CheckService, wo *service.WorkOrderService,
	ledger *service.LedgerService, client chain.Client) *API {
	var mc chain.MockController
	if cfg.Chain.Driver == "mock" {
		if m, ok := client.(*chain.MockChain); ok {
			mc = m
		}
	}
	return &API{cfg: cfg, db: db, sys: sys, auth: auth, risk: risk, recharge: recharge, withdraw: withdraw,
		rwa: rwa, settle: settle, check: check, wo: wo, ledger: ledger, mock: mc}
}

// ---- Common helpers ----

func failBiz(c *gin.Context, err error) {
	var be *e.BizError
	if errors.As(err, &be) {
		resp.Fail(c, be.Code, be.Msg)
		return
	}
	resp.Fail(c, e.CodeInternal, err.Error())
}

func pageParams(c *gin.Context) (int, int) {
	pageNum, _ := strconv.Atoi(c.DefaultQuery("page_num", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", "20"))
	if pageNum < 1 {
		pageNum = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}
	return pageNum, pageSize
}

// pathID parses the :id path parameter
func pathID(c *gin.Context) (int64, bool) {
	return pathIDNamed(c, "id")
}

// pathIDNamed parses a path parameter by name (used when the route parameter is not :id, e.g. :account_id)
func pathIDNamed(c *gin.Context, name string) (int64, bool) {
	id, err := strconv.ParseInt(c.Param(name), 10, 64)
	if err != nil || id <= 0 {
		resp.Fail(c, e.CodeParamError, "invalid path parameter "+name)
		return 0, false
	}
	return id, true
}

// ---- 1. Accounts & permissions ----

type loginReq struct {
	Username string `json:"username" binding:"required"`
	Password string `json:"password" binding:"required"`
}

// Login POST /api/v1/login
func (a *API) Login(c *gin.Context) {
	var req loginReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, e.CodeParamError, "incomplete parameters")
		return
	}
	token, role, err := a.auth.Login(req.Username, req.Password)
	if err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, gin.H{"token": token, "role_code": role})
}

type blacklistAddReq struct {
	ChainID int64  `json:"chain_id"`
	Address string `json:"address" binding:"required"`
	RiskTag string `json:"risk_tag"` // BLACK (default)/FREEZE/WATCH
	Remark  string `json:"remark"`
}

// BlacklistAdd POST /api/v1/sys/blacklist/add
func (a *API) BlacklistAdd(c *gin.Context) {
	var req blacklistAddReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, e.CodeParamError, "incomplete parameters")
		return
	}
	uid, _ := middleware.CurrentUser(c)
	chainID := req.ChainID
	if chainID == 0 {
		chainID = a.cfg.Chain.ChainID
	}
	if err := a.risk.AddBlacklist(chainID, req.Address, req.RiskTag, req.Remark, uid); err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, gin.H{"address": req.Address, "risk_tag": req.RiskTag})
}

// BlacklistList GET /api/v1/sys/blacklist/list
func (a *API) BlacklistList(c *gin.Context) {
	pageNum, pageSize := pageParams(c)
	total, list, err := a.risk.ListBlacklist(pageNum, pageSize)
	if err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, resp.PageData{Total: total, List: list})
}

// ---- 2. CEX deposits & withdrawals ----

type withdrawApplyReq struct {
	AccountID     int64  `json:"account_id" binding:"required"`
	ChainID       int64  `json:"chain_id"`
	AssetSymbol   string `json:"asset_symbol" binding:"required"`
	Amount        string `json:"amount" binding:"required"`
	TargetAddress string `json:"target_address" binding:"required"`
}

// WithdrawApply POST /api/v1/withdraw/apply
func (a *API) WithdrawApply(c *gin.Context) {
	var req withdrawApplyReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, e.CodeParamError, "incomplete parameters")
		return
	}
	amount, err := decimal.NewFromString(req.Amount)
	if err != nil {
		resp.Fail(c, e.CodeParamError, "invalid amount format")
		return
	}
	order, err := a.withdraw.Apply(req.AccountID, req.AssetSymbol, amount, req.TargetAddress)
	if err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, gin.H{"order_no": order.OrderNo, "id": order.ID, "order_status": order.OrderStatus})
}

// WithdrawList GET /api/v1/withdraw/list
func (a *API) WithdrawList(c *gin.Context) {
	pageNum, pageSize := pageParams(c)
	total, list, err := a.withdraw.List(c.Query("status"), pageNum, pageSize)
	if err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, resp.PageData{Total: total, List: list})
}

// WithdrawGet GET /api/v1/withdraw/:id
func (a *API) WithdrawGet(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	order, err := a.withdraw.Get(id)
	if err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, order)
}

type auditReq struct {
	Pass   bool   `json:"pass"`
	Remark string `json:"remark"`
}

// WithdrawRiskAudit POST /api/v1/audit/withdraw/:id/risk
func (a *API) WithdrawRiskAudit(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	var req auditReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, e.CodeParamError, "incomplete parameters")
		return
	}
	uid, _ := middleware.CurrentUser(c)
	if err := a.withdraw.RiskAudit(id, uid, req.Pass, req.Remark); err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, gin.H{"id": id})
}

// WithdrawFundAudit POST /api/v1/audit/withdraw/:id/fund
func (a *API) WithdrawFundAudit(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	var req auditReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, e.CodeParamError, "incomplete parameters")
		return
	}
	uid, _ := middleware.CurrentUser(c)
	if err := a.withdraw.FundAudit(id, uid, req.Pass, req.Remark); err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, gin.H{"id": id})
}

// WithdrawCancel POST /api/v1/withdraw/:id/cancel (manual cancellation for timed-out orders: unfreeze + mark failed)
func (a *API) WithdrawCancel(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	uid, _ := middleware.CurrentUser(c)
	if err := a.withdraw.Cancel(id, uid); err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, gin.H{"id": id})
}

// WithdrawRebroadcast POST /api/v1/withdraw/:id/rebroadcast (manual rebroadcast for timed-out orders)
func (a *API) WithdrawRebroadcast(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	if err := a.withdraw.Rebroadcast(id); err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, gin.H{"id": id})
}

// RechargeList GET /api/v1/recharge/list
func (a *API) RechargeList(c *gin.Context) {
	pageNum, pageSize := pageParams(c)
	total, list, err := a.recharge.List(c.Query("status"), pageNum, pageSize)
	if err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, resp.PageData{Total: total, List: list})
}

// RechargeGet GET /api/v1/recharge/:id
func (a *API) RechargeGet(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	order, err := a.recharge.Get(id)
	if err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, order)
}

// ---- 3. RWA assets ----

type rwaAssetCreateReq struct {
	AssetKind     string `json:"asset_kind" binding:"required"`
	AssetName     string `json:"asset_name" binding:"required"`
	Valuation     string `json:"valuation" binding:"required"`
	ExpireTime    string `json:"expire_time"`
	LegalFileHash string `json:"legal_file_hash"`
	Description   string `json:"description"`
}

// RwaAssetCreate POST /api/v1/rwa/asset/create
func (a *API) RwaAssetCreate(c *gin.Context) {
	var req rwaAssetCreateReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, e.CodeParamError, "incomplete parameters")
		return
	}
	valuation, err := decimal.NewFromString(req.Valuation)
	if err != nil {
		resp.Fail(c, e.CodeParamError, "invalid valuation format")
		return
	}
	var expire *time.Time
	if req.ExpireTime != "" {
		t, perr := time.Parse(time.RFC3339, req.ExpireTime)
		if perr != nil {
			resp.Fail(c, e.CodeParamError, "expire time must be in RFC3339 format")
			return
		}
		expire = &t
	}
	uid, _ := middleware.CurrentUser(c)
	asset, err := a.rwa.CreateAsset(req.AssetKind, req.AssetName, valuation, expire,
		req.LegalFileHash, req.Description, uid)
	if err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, gin.H{"asset_no": asset.AssetNo, "id": asset.ID})
}

// RwaAssetList GET /api/v1/rwa/asset/list
func (a *API) RwaAssetList(c *gin.Context) {
	pageNum, pageSize := pageParams(c)
	total, list, err := a.rwa.ListAssets(c.Query("status"), pageNum, pageSize)
	if err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, resp.PageData{Total: total, List: list})
}

// RwaAssetAudit POST /api/v1/rwa/asset/:id/audit
func (a *API) RwaAssetAudit(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	var req auditReq
	_ = c.ShouldBindJSON(&req)
	uid, _ := middleware.CurrentUser(c)
	if err := a.rwa.AuditAsset(id, uid, req.Pass, req.Remark); err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, gin.H{"id": id, "pass": req.Pass})
}

type rwaIssueCreateReq struct {
	RwaAssetID      int64  `json:"rwa_asset_id" binding:"required"`
	ChainID         int64  `json:"chain_id"`
	ReceiverAddress string `json:"receiver_address" binding:"required"`
}

// RwaIssueCreate POST /api/v1/rwa/issue/create
func (a *API) RwaIssueCreate(c *gin.Context) {
	var req rwaIssueCreateReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, e.CodeParamError, "incomplete parameters")
		return
	}
	uid, _ := middleware.CurrentUser(c)
	issue, err := a.rwa.CreateIssue(req.RwaAssetID, req.ReceiverAddress, uid)
	if err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, gin.H{"issue_no": issue.IssueNo, "id": issue.ID, "status": issue.Status})
}

type redeemApplyReq struct {
	RwaAssetID      int64  `json:"rwa_asset_id" binding:"required"`
	TokenID         string `json:"token_id" binding:"required"`
	ReceiverAddress string `json:"receiver_address" binding:"required"`
}

// RwaRedeemApply POST /api/v1/rwa/redeem/apply
func (a *API) RwaRedeemApply(c *gin.Context) {
	var req redeemApplyReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, e.CodeParamError, "incomplete parameters")
		return
	}
	tokenID, err := decimal.NewFromString(req.TokenID)
	if err != nil {
		resp.Fail(c, e.CodeParamError, "invalid tokenId format")
		return
	}
	apply, err := a.rwa.ApplyRedeem(req.RwaAssetID, tokenID, req.ReceiverAddress)
	if err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, gin.H{"apply_no": apply.ApplyNo, "id": apply.ID, "redeem_amount": apply.RedeemAmount.String()})
}

// RwaRedeemList GET /api/v1/rwa/redeem/list
func (a *API) RwaRedeemList(c *gin.Context) {
	pageNum, pageSize := pageParams(c)
	total, list, err := a.rwa.ListRedeems(c.Query("status"), pageNum, pageSize)
	if err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, resp.PageData{Total: total, List: list})
}

// RwaRedeemAudit POST /api/v1/rwa/redeem/:id/audit (redemption audit: approval generates a settlement order)
func (a *API) RwaRedeemAudit(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	var req auditReq
	_ = c.ShouldBindJSON(&req)
	uid, _ := middleware.CurrentUser(c)
	if err := a.rwa.AuditRedeem(id, uid, req.Pass, req.Remark); err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, gin.H{"id": id, "pass": req.Pass})
}

// RwaIssueList GET /api/v1/rwa/issue/list
func (a *API) RwaIssueList(c *gin.Context) {
	pageNum, pageSize := pageParams(c)
	total, list, err := a.rwa.ListIssues(pageNum, pageSize)
	if err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, resp.PageData{Total: total, List: list})
}

// ---- 4. Stablecoin settlement ----

// SettleList GET /api/v1/stable/settle/list
func (a *API) SettleList(c *gin.Context) {
	pageNum, pageSize := pageParams(c)
	total, list, err := a.settle.List(c.Query("status"), pageNum, pageSize)
	if err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, resp.PageData{Total: total, List: list})
}

// SettleAudit POST /api/v1/audit/stable/:id
func (a *API) SettleAudit(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	var req auditReq
	_ = c.ShouldBindJSON(&req)
	uid, _ := middleware.CurrentUser(c)
	if err := a.settle.Audit(id, uid, req.Pass); err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, gin.H{"id": id, "pass": req.Pass})
}

// ---- 5. Ledger, reconciliation & work orders ----

// AccountBalance GET /api/v1/account/balance/:account_id
func (a *API) AccountBalance(c *gin.Context) {
	id, ok := pathIDNamed(c, "account_id") // route parameter registered as :account_id, differs from the default :id
	if !ok {
		return
	}
	balances, err := a.ledger.ListBalances(id)
	if err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, balances)
}

// AccountList GET /api/v1/account/list (helper for ledger review)
func (a *API) AccountList(c *gin.Context) {
	pageNum, pageSize := pageParams(c)
	q := a.db.Model(&model.Account{})
	var total int64
	if err := q.Count(&total).Error; err != nil {
		failBiz(c, err)
		return
	}
	var list []model.Account
	if err := q.Order("id ASC").Offset((pageNum - 1) * pageSize).Limit(pageSize).Find(&list).Error; err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, resp.PageData{Total: total, List: list})
}

// FlowList GET /api/v1/flow/list (read-only audit query of fund flows)
func (a *API) FlowList(c *gin.Context) {
	pageNum, pageSize := pageParams(c)
	accID, _ := strconv.ParseInt(c.Query("account_id"), 10, 64)
	total, list, err := a.ledger.ListFlows(accID, pageNum, pageSize)
	if err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, resp.PageData{Total: total, List: list})
}

type checkManualReq struct {
	CheckType string `json:"check_type" binding:"required"`
}

// CheckManual POST /api/v1/check/manual
func (a *API) CheckManual(c *gin.Context) {
	var req checkManualReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, e.CodeParamError, "incomplete parameters")
		return
	}
	record, err := a.check.Run(c.Request.Context(), req.CheckType)
	if err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, gin.H{"check_no": record.CheckNo, "check_result": record.CheckResult,
		"chain_balance": record.ChainBalance.String(), "ledger_balance": record.LedgerBalance.String()})
}

// CheckList GET /api/v1/check/list
func (a *API) CheckList(c *gin.Context) {
	pageNum, pageSize := pageParams(c)
	total, list, err := a.check.List(c.Query("check_type"), pageNum, pageSize)
	if err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, resp.PageData{Total: total, List: list})
}

// WorkOrderList GET /api/v1/workorder/list
func (a *API) WorkOrderList(c *gin.Context) {
	pageNum, pageSize := pageParams(c)
	total, list, err := a.wo.List(c.Query("status"), c.Query("work_type"), pageNum, pageSize)
	if err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, resp.PageData{Total: total, List: list})
}

type workOrderHandleReq struct {
	Status string `json:"status" binding:"required"` // PROCESSING / REVIEW
	Note   string `json:"note"`
}

// WorkOrderHandle PUT /api/v1/workorder/:id/handle
func (a *API) WorkOrderHandle(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	var req workOrderHandleReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, e.CodeParamError, "incomplete parameters")
		return
	}
	uid, _ := middleware.CurrentUser(c)
	var err error
	switch req.Status {
	case model.WorkOrderProcessing:
		err = a.wo.Handle(id, uid, req.Note)
	case model.WorkOrderReview:
		err = a.wo.SubmitReview(id, uid, req.Note)
	default:
		resp.Fail(c, e.CodeParamError, "status only supports PROCESSING/REVIEW")
		return
	}
	if err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, gin.H{"id": id, "status": req.Status})
}

type workOrderReviewReq struct {
	Note string `json:"note"`
}

// WorkOrderReview PUT /api/v1/workorder/:id/review (review and close out)
func (a *API) WorkOrderReview(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	var req workOrderReviewReq
	_ = c.ShouldBindJSON(&req)
	uid, _ := middleware.CurrentUser(c)
	if err := a.wo.ReviewFinish(id, uid, req.Note); err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, gin.H{"id": id, "status": model.WorkOrderFinished})
}

// ---- 6. System configuration ----

// SyncPointGet GET /api/v1/config/chain/sync-point
func (a *API) SyncPointGet(c *gin.Context) {
	var list []model.ChainSyncPoint
	if err := a.db.Find(&list).Error; err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, list)
}

type syncPointPutReq struct {
	ContractAddress  string `json:"contract_address" binding:"required"`
	LastSyncedBlock  int64  `json:"last_synced_block"`
}

// SyncPointPut PUT /api/v1/config/chain/sync-point (ops endpoint: reset the sync point)
func (a *API) SyncPointPut(c *gin.Context) {
	var req syncPointPutReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, e.CodeParamError, "incomplete parameters")
		return
	}
	if err := a.db.Model(&model.ChainSyncPoint{}).
		Where("chain_id = ? AND contract_address = ?", a.cfg.Chain.ChainID, req.ContractAddress).
		Updates(map[string]interface{}{"last_synced_block": req.LastSyncedBlock, "update_time": gorm.Expr("now()")}).Error; err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, gin.H{"contract_address": req.ContractAddress, "last_synced_block": req.LastSyncedBlock})
}

// ConfigList GET /api/v1/config/sys dynamic system config list (hot-reloadable from the admin console)
func (a *API) ConfigList(c *gin.Context) {
	list, err := a.sys.All()
	if err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, list)
}

type sysConfigPutReq struct {
	ConfigKey   string `json:"config_key" binding:"required"`
	ConfigValue string `json:"config_value" binding:"required"`
	Remark      string `json:"remark"`
}

// ConfigPut PUT /api/v1/config/sys update dynamic config from the admin console (confirm threshold/risk limits/pending timeout minutes; effective immediately, no restart)
func (a *API) ConfigPut(c *gin.Context) {
	var req sysConfigPutReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, e.CodeParamError, "incomplete parameters")
		return
	}
	// Key whitelist: only declared config keys are allowed
	switch req.ConfigKey {
	case sysconf.KeyConfirmThreshold, sysconf.KeyFinalThreshold,
		sysconf.KeyWithdrawSingleLimit, sysconf.KeyWithdrawDailyLimit, sysconf.KeyPendingTimeoutMinutes:
	default:
		resp.Fail(c, e.CodeParamError, "unsupported config key: "+req.ConfigKey)
		return
	}
	if err := a.sys.Set(req.ConfigKey, req.ConfigValue, req.Remark); err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, gin.H{"config_key": req.ConfigKey, "config_value": req.ConfigValue})
}

// ---- Demo helpers (only effective with the mock driver, for end-to-end demos of failure scenarios) ----

type demoDepositReq struct {
	From    string `json:"from" binding:"required"`
	Amount  string `json:"amount" binding:"required"`
}

// DemoDeposit POST /api/v1/demo/deposit simulate a user deposit into the hot wallet
func (a *API) DemoDeposit(c *gin.Context) {
	if a.mock == nil {
		resp.Fail(c, e.CodeForbidden, "demo endpoints are only supported by the mock driver")
		return
	}
	var req demoDepositReq
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Fail(c, e.CodeParamError, "incomplete parameters")
		return
	}
	amount, err := decimal.NewFromString(req.Amount)
	if err != nil {
		resp.Fail(c, e.CodeParamError, "invalid amount format")
		return
	}
	raw := amount.Mul(decimal.New(1, a.cfg.Chain.TokenDecimals)).BigInt()
	txHash, err := a.mock.SimulateDeposit(req.From, a.cfg.Chain.HotWalletAddress, a.cfg.Chain.Contracts.USDC, raw)
	if err != nil {
		failBiz(c, err)
		return
	}
	resp.OK(c, gin.H{"tx_hash": txHash, "amount": req.Amount, "note": "credited automatically after block confirmations"})
}

type demoReorgReq struct {
	Depth int `json:"depth"`
}

// DemoReorg POST /api/v1/demo/reorg simulate a chain reorg rollback
func (a *API) DemoReorg(c *gin.Context) {
	if a.mock == nil {
		resp.Fail(c, e.CodeForbidden, "demo endpoints are only supported by the mock driver")
		return
	}
	var req demoReorgReq
	_ = c.ShouldBindJSON(&req)
	if req.Depth <= 0 {
		req.Depth = 5
	}
	a.mock.RequestReorg(req.Depth)
	resp.OK(c, gin.H{"reorg_depth": req.Depth, "note": "the indexer will detect it and create reversal entries in the next round"})
}

// DemoFailNext POST /api/v1/demo/fail-next-tx make the next on-chain transaction fail
func (a *API) DemoFailNext(c *gin.Context) {
	if a.mock == nil {
		resp.Fail(c, e.CodeForbidden, "demo endpoints are only supported by the mock driver")
		return
	}
	a.mock.FailNextTx()
	resp.OK(c, gin.H{"note": "the next broadcast transaction will fail on-chain"})
}
