// Web3资产业务中台 服务入口
// 架构：公共底座（链索引/交易网关/资金台账/风控/对账/工单）+ 三大业务域（CEX充提/RWA/稳定币结算）
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"

	"web3-asset-platform/internal/api"
	"web3-asset-platform/internal/chain"
	"web3-asset-platform/internal/config"
	"web3-asset-platform/internal/cron"
	"web3-asset-platform/internal/database"
	"web3-asset-platform/internal/gateway"
	"web3-asset-platform/internal/indexer"
	"web3-asset-platform/internal/model"
	"web3-asset-platform/internal/pkg/jwtx"
	"web3-asset-platform/internal/pkg/notify"
	"web3-asset-platform/internal/pkg/sysconf"
	"web3-asset-platform/internal/pkg/u"
	"web3-asset-platform/internal/router"
	"web3-asset-platform/internal/service"
)

func main() {
	cfgPath := flag.String("config", "config.yaml", "配置文件路径")
	flag.Parse()

	// 1. 配置
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		log.Fatalf("加载配置失败: %v", err)
	}
	jwtx.Secret = []byte(cfg.JWT.Secret)
	jwtx.ExpireHours = cfg.JWT.ExpireHours

	// 2. 数据库：进程内嵌入式 PostgreSQL（本机无需安装），或外部 DSN
	if cfg.Database.Embedded {
		stopPG, err := database.StartEmbedded(cfg)
		if err != nil {
			log.Fatalf("启动嵌入式PostgreSQL失败: %v", err)
		}
		defer stopPG()
		cfg.Database.DSN = database.EmbeddedDSN(cfg.Database.EmbeddedPort)
		log.Printf("[db] 嵌入式 PostgreSQL 已启动 port=%d", cfg.Database.EmbeddedPort)
	}
	db, err := database.Open(cfg)
	if err != nil {
		log.Fatalf("%v", err)
	}
	if cfg.Database.AutoInit {
		if err := database.EnsureSchema(db, "scripts/init.sql"); err != nil {
			log.Fatalf("初始化数据库表失败: %v", err)
		}
	}

	// 3. 链客户端（mock / eth 双驱动）
	var client chain.Client
	switch cfg.Chain.Driver {
	case "eth":
		client, err = chain.NewEthClient(cfg)
		if err != nil {
			log.Fatalf("连接以太坊节点失败: %v", err)
		}
		log.Printf("[chain] eth driver 已连接 rpc=%s chainID=%d", cfg.Chain.RpcURL, cfg.Chain.ChainID)
	default:
		autoMine := time.Duration(cfg.Chain.MockBlockIntervalMs) * time.Millisecond
		client = chain.NewMockChain(cfg.Chain.ChainID, autoMine, cfg.Chain.TokenDecimals)
		log.Printf("[chain] mock driver 已启动 (自动出块间隔=%v)", autoMine)
	}

	// 4. 公共底座服务装配（依赖注入）
	notifier := notify.Build(cfg.Alert.WebhookURL) // 告警外发链（日志+可选webhook）
	sys := sysconf.New(db, map[string]string{ // 动态配置默认值（yaml 兜底，后台可覆盖）
		sysconf.KeyConfirmThreshold:      strconv.Itoa(cfg.Chain.ConfirmThreshold),
		sysconf.KeyFinalThreshold:        strconv.Itoa(cfg.Chain.FinalThreshold),
		sysconf.KeyWithdrawSingleLimit:   cfg.Risk.WithdrawSingleLimit,
		sysconf.KeyWithdrawDailyLimit:     cfg.Risk.WithdrawDailyLimit,
		sysconf.KeyPendingTimeoutMinutes: strconv.Itoa(cfg.Gateway.PendingTimeoutMinutes),
	})
	ledger := service.NewLedgerService(db)
	wo := service.NewWorkOrderService(db, notifier)
	risk := service.NewRiskService(db, cfg, sys)
	gw := gateway.New(db, client, cfg, sys, notifier)

	rechargeSvc := service.NewRechargeService(db, ledger, risk, wo, sys,
		cfg.Chain.ChainID, cfg.Chain.ConfirmThreshold, cfg.Chain.TokenDecimals, cfg.Chain.Contracts.USDC)
	withdrawSvc := service.NewWithdrawService(db, ledger, risk, wo, gw, cfg.Chain.ChainID, cfg.Chain.TokenDecimals)
	settleSvc := service.NewStableSettleService(db, ledger, gw, wo, cfg.Chain.ChainID, cfg.Chain.TokenDecimals)
	rwaSvc := service.NewRwaService(db, ledger, settleSvc, gw, wo, client, cfg.Chain.ChainID, cfg.Chain.Contracts.RWANFT)
	checkSvc := service.NewCheckService(db, client, cfg, ledger, wo, notifier)
	authSvc := service.NewAuthService(db)

	// 5. 业务回调注册：交易网关状态机 → 各业务域
	gw.RegisterCallback(model.BizTypeWithdraw, withdrawSvc.OnTxStatus)
	gw.RegisterCallback(model.BizTypeStableTransfer, settleSvc.OnTxStatus) // 结算台账扣减/解冻
	gw.RegisterCallback(model.BizTypeStableTransfer, rwaSvc.OnSettleTxStatus) // RWA兑付推进
	gw.RegisterCallback(model.BizTypeRwaMint, rwaSvc.OnMintTxStatus)
	gw.RegisterCallback(model.BizTypeRwaBurn, rwaSvc.OnBurnTxStatus)

	// 6. 种子数据（幂等）
	if cfg.SeedDemo {
		seed := service.NewSeedService(db, ledger, cfg, client)
		if err := seed.Run(); err != nil {
			log.Fatalf("初始化种子数据失败: %v", err)
		}
	}

	// 7. 链索引器启动（公共底座核心）：合约绑定注册制（业务可插拔，不改底座代码）
	idx := indexer.New(db, client, cfg, gw, wo, notifier)
	hot := u.NormalizeAddress(cfg.Chain.HotWalletAddress)
	// USDC 合约绑定：充值入账（to=热钱包）+ 回滚冲红 + 事件重激活
	idx.Bind(cfg.Chain.Contracts.USDC, indexer.ContractBinding{
		Decimals: cfg.Chain.TokenDecimals,
		Handler: func(lg chain.ChainLog, from, to string, value *big.Int) error {
			if u.NormalizeAddress(to) == hot {
				return rechargeSvc.OnDepositEvent(lg.TxHash, uint64(lg.LogIndex), int64(lg.BlockNumber),
					lg.BlockHash, from, to, decimal.NewFromBigInt(value, -cfg.Chain.TokenDecimals))
			}
			return nil // 非充值方向（提现/结算出账）：底座通用校验已覆盖
		},
		Reactivate: rechargeSvc.ReactivateOrder,
		OnRollback: rechargeSvc.RollbackFrom,
	})
	// RWA NFT 合约绑定：Mint/Burn 事件由底座通用校验处理
	idx.Bind(cfg.Chain.Contracts.RWANFT, indexer.ContractBinding{AsNFT: true})
	// 同步完成钩子：充值订单确认数推进
	idx.SetSyncHook(func(latest int64) error {
		_, err := rechargeSvc.UpdateConfirmations(latest)
		return err
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go idx.Run(ctx)

	// 8. 定时任务
	cr := cron.New(cfg, sys, gw, checkSvc, ledger)
	cr.Start(ctx)

	// 9. HTTP 服务
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Logger(), gin.Recovery())
	apiHandler := api.New(cfg, db, sys, authSvc, risk, rechargeSvc, withdrawSvc, rwaSvc,
		settleSvc, checkSvc, wo, ledger, client)
	router.Register(r, apiHandler)

	srv := &http.Server{
		Addr:    fmt.Sprintf(":%d", cfg.Server.Port),
		Handler: r,
	}
	go func() {
		log.Printf("[server] Web3资产业务中台已启动 http://127.0.0.1:%d", cfg.Server.Port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("HTTP 服务异常: %v", err)
		}
	}()

	// 10. 优雅退出
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	log.Println("[server] 收到退出信号，正在关闭...")
	cancel()
	cr.Stop()
	shutdownCtx, sc := context.WithTimeout(context.Background(), 5*time.Second)
	defer sc()
	_ = srv.Shutdown(shutdownCtx)
	log.Println("[server] 已退出")
}
