// Web3 asset business platform - server entrypoint
// Architecture: shared foundation (chain indexer / transaction gateway / fund ledger / risk control / reconciliation / work orders) + three business domains (CEX deposits & withdrawals / RWA / stablecoin settlement)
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
	cfgPath := flag.String("config", "config.yaml", "path to the config file")
	flag.Parse()

	// 1. Configuration
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		log.Fatalf("failed to load config: %v", err)
	}
	jwtx.Secret = []byte(cfg.JWT.Secret)
	jwtx.ExpireHours = cfg.JWT.ExpireHours

	// 2. Database: in-process embedded PostgreSQL (no local install needed), or external DSN
	if cfg.Database.Embedded {
		stopPG, err := database.StartEmbedded(cfg)
		if err != nil {
			log.Fatalf("failed to start embedded PostgreSQL: %v", err)
		}
		defer stopPG()
		cfg.Database.DSN = database.EmbeddedDSN(cfg.Database.EmbeddedPort)
		log.Printf("[db] embedded PostgreSQL started port=%d", cfg.Database.EmbeddedPort)
	}
	db, err := database.Open(cfg)
	if err != nil {
		log.Fatalf("%v", err)
	}
	if cfg.Database.AutoInit {
		if err := database.EnsureSchema(db, "scripts/init.sql"); err != nil {
			log.Fatalf("failed to initialize database schema: %v", err)
		}
	}

	// 3. Chain client (mock / eth dual drivers)
	var client chain.Client
	switch cfg.Chain.Driver {
	case "eth":
		client, err = chain.NewEthClient(cfg)
		if err != nil {
			log.Fatalf("failed to connect to the Ethereum node: %v", err)
		}
		log.Printf("[chain] eth driver connected rpc=%s chainID=%d", cfg.Chain.RpcURL, cfg.Chain.ChainID)
	default:
		autoMine := time.Duration(cfg.Chain.MockBlockIntervalMs) * time.Millisecond
		client = chain.NewMockChain(cfg.Chain.ChainID, autoMine, cfg.Chain.TokenDecimals)
		log.Printf("[chain] mock driver started (auto block interval=%v)", autoMine)
	}

	// 4. Shared foundation service assembly (dependency injection)
	notifier := notify.Build(cfg.Alert.WebhookURL) // alert delivery channel (log + optional webhook)
	sys := sysconf.New(db, map[string]string{ // dynamic config defaults (yaml fallback, overridable from the admin console)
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

	// 5. Business callback registration: transaction gateway state machine -> business domains
	gw.RegisterCallback(model.BizTypeWithdraw, withdrawSvc.OnTxStatus)
	gw.RegisterCallback(model.BizTypeStableTransfer, settleSvc.OnTxStatus) // settlement ledger debit/unfreeze
	gw.RegisterCallback(model.BizTypeStableTransfer, rwaSvc.OnSettleTxStatus) // RWA redemption progress
	gw.RegisterCallback(model.BizTypeRwaMint, rwaSvc.OnMintTxStatus)
	gw.RegisterCallback(model.BizTypeRwaBurn, rwaSvc.OnBurnTxStatus)

	// 6. Seed data (idempotent)
	if cfg.SeedDemo {
		seed := service.NewSeedService(db, ledger, cfg, client)
		if err := seed.Run(); err != nil {
			log.Fatalf("failed to seed initial data: %v", err)
		}
	}

	// 7. Start the chain indexer (shared foundation core): contract binding registry (pluggable business handlers, no foundation changes)
	idx := indexer.New(db, client, cfg, gw, wo, notifier)
	hot := u.NormalizeAddress(cfg.Chain.HotWalletAddress)
	// USDC contract binding: deposit crediting (to=hot wallet) + rollback reversal entries + event reactivation
	idx.Bind(cfg.Chain.Contracts.USDC, indexer.ContractBinding{
		Decimals: cfg.Chain.TokenDecimals,
		Handler: func(lg chain.ChainLog, from, to string, value *big.Int) error {
			if u.NormalizeAddress(to) == hot {
				return rechargeSvc.OnDepositEvent(lg.TxHash, uint64(lg.LogIndex), int64(lg.BlockNumber),
					lg.BlockHash, from, to, decimal.NewFromBigInt(value, -cfg.Chain.TokenDecimals))
			}
			return nil // non-deposit direction (withdrawal/settlement outflow): covered by the foundation's generic checks
		},
		Reactivate: rechargeSvc.ReactivateOrder,
		OnRollback: rechargeSvc.RollbackFrom,
	})
	// RWA NFT contract binding: Mint/Burn events handled by the foundation's generic checks
	idx.Bind(cfg.Chain.Contracts.RWANFT, indexer.ContractBinding{AsNFT: true})
	// sync completion hook: advance deposit order confirmations
	idx.SetSyncHook(func(latest int64) error {
		_, err := rechargeSvc.UpdateConfirmations(latest)
		return err
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go idx.Run(ctx)

	// 8. Scheduled jobs
	cr := cron.New(cfg, sys, gw, checkSvc, ledger)
	cr.Start(ctx)

	// 9. HTTP server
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
		log.Printf("[server] Web3 asset business platform started http://127.0.0.1:%d", cfg.Server.Port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("HTTP server error: %v", err)
		}
	}()

	// 10. Graceful shutdown
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	log.Println("[server] shutdown signal received, closing...")
	cancel()
	cr.Stop()
	shutdownCtx, sc := context.WithTimeout(context.Background(), 5*time.Second)
	defer sc()
	_ = srv.Shutdown(shutdownCtx)
	log.Println("[server] exited")
}
