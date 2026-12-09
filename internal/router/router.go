// Package router 路由注册 + RBAC 权限矩阵
package router

import (
	"github.com/gin-gonic/gin"

	"web3-asset-platform/internal/api"
	"web3-asset-platform/internal/middleware"
	"web3-asset-platform/internal/model"
)

// Register 注册全部路由（接口清单与《接口与表设计》一致）
func Register(r *gin.Engine, a *api.API) {
	r.GET("/healthz", func(c *gin.Context) { c.JSON(200, gin.H{"status": "ok"}) })

	v1 := r.Group("/api/v1")

	// 公开：登录
	v1.POST("/login", a.Login)

	// 认证组
	auth := v1.Group("", middleware.AuthJWT())

	// ---- 权限矩阵 ----
	// 运营：业务录入；风控：审核/名单；会计：资金复核/对账/工单；管理员：全量
	auth.POST("/sys/blacklist/add", middleware.RequireRoles(model.RoleRisk), a.BlacklistAdd)
	auth.GET("/sys/blacklist/list", middleware.RequireRoles(), a.BlacklistList)

	// CEX 充提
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

	// 稳定币结算
	auth.GET("/stable/settle/list", middleware.RequireRoles(), a.SettleList)
	auth.POST("/audit/stable/:id", middleware.RequireRoles(model.RoleAccountant, model.RoleRisk), a.SettleAudit)

	// 台账 & 对账 & 工单
	auth.GET("/account/balance/:account_id", middleware.RequireRoles(), a.AccountBalance)
	auth.GET("/account/list", middleware.RequireRoles(), a.AccountList)
	auth.GET("/flow/list", middleware.RequireRoles(), a.FlowList)
	auth.POST("/check/manual", middleware.RequireRoles(model.RoleAccountant), a.CheckManual)
	auth.GET("/check/list", middleware.RequireRoles(), a.CheckList)
	auth.GET("/workorder/list", middleware.RequireRoles(), a.WorkOrderList)
	auth.PUT("/workorder/:id/handle", middleware.RequireRoles(model.RoleAccountant), a.WorkOrderHandle)
	auth.PUT("/workorder/:id/review", middleware.RequireRoles(model.RoleAccountant), a.WorkOrderReview)

	// 系统配置
	auth.GET("/config/chain/sync-point", middleware.RequireRoles(), a.SyncPointGet)
	auth.PUT("/config/chain/sync-point", middleware.RequireRoles(model.RoleAdmin), a.SyncPointPut)
	// 系统动态配置（后台可配置热更新）
	auth.GET("/config/sys", middleware.RequireRoles(), a.ConfigList)
	auth.PUT("/config/sys", middleware.RequireRoles(model.RoleAdmin), a.ConfigPut)

	// 演示辅助（仅 mock 驱动，用于端到端演示链异常场景）
	auth.POST("/demo/deposit", middleware.RequireRoles(), a.DemoDeposit)
	auth.POST("/demo/reorg", middleware.RequireRoles(), a.DemoReorg)
	auth.POST("/demo/fail-next-tx", middleware.RequireRoles(), a.DemoFailNext)
}
