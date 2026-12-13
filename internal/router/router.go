// Package router route registration + RBAC permission matrix
package router

import (
	"github.com/gin-gonic/gin"

	"web3-asset-platform/internal/api"
	"web3-asset-platform/internal/middleware"
	"web3-asset-platform/internal/model"
)

// Register registers all routes (endpoint list matches the API & schema design doc)
func Register(r *gin.Engine, a *api.API) {
	r.GET("/healthz", func(c *gin.Context) { c.JSON(200, gin.H{"status": "ok"}) })

	v1 := r.Group("/api/v1")

	// Public: login
	v1.POST("/login", a.Login)

	// Authenticated group
	auth := v1.Group("", middleware.AuthJWT())

	// ---- Permission matrix ----
	// Operator: business entry; Risk: audits/blacklist; Accountant: fund review/reconciliation/work orders; Admin: full access
	auth.POST("/sys/blacklist/add", middleware.RequireRoles(model.RoleRisk), a.BlacklistAdd)
	auth.GET("/sys/blacklist/list", middleware.RequireRoles(), a.BlacklistList)

	// CEX deposits & withdrawals
	auth.POST("/withdraw/apply", middleware.RequireRoles(model.RoleOperator), a.WithdrawApply)
	auth.GET("/withdraw/list", middleware.RequireRoles(), a.WithdrawList)
	auth.GET("/withdraw/:id", middleware.RequireRoles(), a.WithdrawGet)
	auth.POST("/withdraw/:id/cancel", middleware.RequireRoles(model.RoleAccountant), a.WithdrawCancel)
	auth.POST("/withdraw/:id/rebroadcast", middleware.RequireRoles(model.RoleAccountant), a.WithdrawRebroadcast)
	auth.GET("/recharge/list", middleware.RequireRoles(), a.RechargeList)
	auth.GET("/recharge/:id", middleware.RequireRoles(), a.RechargeGet)
	auth.POST("/audit/withdraw/:id/risk", middleware.RequireRoles(model.RoleRisk), a.WithdrawRiskAudit)
	auth.POST("/audit/withdraw/:id/fund", middleware.RequireRoles(model.RoleAccountant), a.WithdrawFundAudit)

	// RWA
	auth.POST("/rwa/asset/create", middleware.RequireRoles(model.RoleOperator), a.RwaAssetCreate)
	auth.GET("/rwa/asset/list", middleware.RequireRoles(), a.RwaAssetList)
	auth.POST("/rwa/asset/:id/audit", middleware.RequireRoles(model.RoleRisk), a.RwaAssetAudit)
	auth.POST("/rwa/issue/create", middleware.RequireRoles(model.RoleOperator), a.RwaIssueCreate)
	auth.GET("/rwa/issue/list", middleware.RequireRoles(), a.RwaIssueList)
	auth.POST("/rwa/redeem/apply", middleware.RequireRoles(model.RoleOperator), a.RwaRedeemApply)
	auth.GET("/rwa/redeem/list", middleware.RequireRoles(), a.RwaRedeemList)
	auth.POST("/rwa/redeem/:id/audit", middleware.RequireRoles(model.RoleRisk), a.RwaRedeemAudit)

	// Stablecoin settlement
	auth.GET("/stable/settle/list", middleware.RequireRoles(), a.SettleList)
	auth.POST("/audit/stable/:id", middleware.RequireRoles(model.RoleAccountant, model.RoleRisk), a.SettleAudit)

	// Ledger, reconciliation & work orders
	auth.GET("/account/balance/:account_id", middleware.RequireRoles(), a.AccountBalance)
	auth.GET("/account/list", middleware.RequireRoles(), a.AccountList)
	auth.GET("/flow/list", middleware.RequireRoles(), a.FlowList)
	auth.POST("/check/manual", middleware.RequireRoles(model.RoleAccountant), a.CheckManual)
	auth.GET("/check/list", middleware.RequireRoles(), a.CheckList)
	auth.GET("/workorder/list", middleware.RequireRoles(), a.WorkOrderList)
	auth.PUT("/workorder/:id/handle", middleware.RequireRoles(model.RoleAccountant), a.WorkOrderHandle)
	auth.PUT("/workorder/:id/review", middleware.RequireRoles(model.RoleAccountant), a.WorkOrderReview)

	// System configuration
	auth.GET("/config/chain/sync-point", middleware.RequireRoles(), a.SyncPointGet)
	auth.PUT("/config/chain/sync-point", middleware.RequireRoles(model.RoleAdmin), a.SyncPointPut)
	// Dynamic system config (hot-reloadable from the admin console)
	auth.GET("/config/sys", middleware.RequireRoles(), a.ConfigList)
	auth.PUT("/config/sys", middleware.RequireRoles(model.RoleAdmin), a.ConfigPut)

	// Demo helpers (mock driver only, for end-to-end demos of chain failure scenarios)
	auth.POST("/demo/deposit", middleware.RequireRoles(), a.DemoDeposit)
	auth.POST("/demo/reorg", middleware.RequireRoles(), a.DemoReorg)
	auth.POST("/demo/fail-next-tx", middleware.RequireRoles(), a.DemoFailNext)
}
