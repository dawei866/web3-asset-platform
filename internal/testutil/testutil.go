// Package testutil provides integration test infrastructure:
//   - built-in embedded PostgreSQL (embedded-postgres); all integration tests run without installing a local DB.
//     Alternatively point TEST_DATABASE_DSN to an external PG (shared-DB mode, tables reset between cases)
//   - each test case gets an isolated database + a service wiring identical to cmd/server/main.go
//   - MockChain autoMine=0: block advancement is controlled explicitly by tests, guaranteeing determinism
package testutil

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	embeddedpostgres "github.com/fergusstrange/embedded-postgres"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"

	"web3-asset-platform/internal/chain"
	"web3-asset-platform/internal/config"
	"web3-asset-platform/internal/database"
	"web3-asset-platform/internal/gateway"
	"web3-asset-platform/internal/indexer"
	"web3-asset-platform/internal/model"
	"web3-asset-platform/internal/pkg/sysconf"
	"web3-asset-platform/internal/pkg/u"
	"web3-asset-platform/internal/service"
)

var (
	externalDSN string // external-DB mode when TEST_DATABASE_DSN is provided
	adminDSN    string // admin connection in embedded mode (create/drop databases)
	pgInstance  *embeddedpostgres.EmbeddedPostgres
	pgDataDir   string
	stopOnce    sync.Once
)

// Run is the TestMain entry: starts/stops the embedded PostgreSQL and returns the test exit code.
func Run(m *testing.M) int {
	externalDSN = strings.TrimSpace(os.Getenv("TEST_DATABASE_DSN"))
	if externalDSN != "" {
		fmt.Println("[testutil] external database TEST_DATABASE_DSN mode")
		return m.Run()
	}

	port, err := freePort()
	if err != nil {
		fmt.Fprintf(os.Stderr, "[testutil] failed to get a free port: %v\n", err)
		return 1
	}
	pgDataDir = filepath.Join(os.TempDir(), fmt.Sprintf("web3pg-it-%d", port))
	_ = os.RemoveAll(pgDataDir)

	cfg := embeddedpostgres.DefaultConfig().
		Version(embeddedpostgres.V16). // PG18.x Windows binaries crash in post-bootstrap (0xC0000005), 16.9 is stable
		Port(uint32(port)).
		Username("postgres").
		Password("postgres").
		Database("web3test").
		DataPath(pgDataDir).
		Locale("C"). // the default GBK locale on Chinese Windows crashes the initdb subprocess
		Encoding("UTF8").
		StartTimeout(5 * time.Minute) // first run includes binary download
	pgInstance = embeddedpostgres.NewDatabase(cfg)
	if err := pgInstance.Start(); err != nil {
		_ = pgInstance.Stop()
		_ = os.RemoveAll(pgDataDir)
		fmt.Fprintf(os.Stderr, "[testutil] failed to start embedded PostgreSQL: %v\n"+
			"(hint: Windows requires Microsoft Visual C++ 2013+ runtime; or set TEST_DATABASE_DSN to an external PG)\n", err)
		return 1
	}
	adminDSN = fmt.Sprintf("host=127.0.0.1 user=postgres password=postgres dbname=web3test port=%d sslmode=disable TimeZone=Asia/Shanghai", port)

	code := m.Run()

	stopOnce.Do(func() {
		_ = pgInstance.Stop()
		_ = os.RemoveAll(pgDataDir)
	})
	return code
}

// Env is the full runtime environment of a single test case (isolated database + all services).
type Env struct {
	Cfg       *config.Config
	DSN       string
	DB        *gorm.DB
	Sys       *sysconf.Store
	Mock      *chain.MockChain
	Ledger    *service.LedgerService
	Risk      *service.RiskService
	WO        *service.WorkOrderService
	GW        *gateway.Gateway
	Recharge  *service.RechargeService
	Withdraw  *service.WithdrawService
	Settle    *service.StableSettleService
	Rwa       *service.RwaService
	Check     *service.CheckService
	Idx       *indexer.Indexer
	User1ID   int64 // demo user 1 (initial 10000 USDC)
	User2ID   int64 // demo user 2 (initial 5000 USDC)
	SpecialID int64 // stablecoin settlement dedicated account (initial 100000 USDC)
}

// New builds an isolated environment for a single test: create database → create tables
// (including the flow-immutability trigger) → seed data → wire services
func New(t *testing.T) *Env {
	t.Helper()
	e := &Env{}

	if externalDSN != "" {
		e.DSN = externalDSN
		e.DB = mustOpen(t, e.DSN)
		resetSchema(t, e.DB) // shared-DB mode: drop and recreate for case isolation
	} else {
		if adminDSN == "" {
			t.Fatal("test database not initialized (make sure TestMain calls testutil.Run)")
		}
		admin := mustOpen(t, adminDSN)
		dbName := "it_" + randName()
		if err := admin.Exec(fmt.Sprintf(`CREATE DATABASE "%s"`, dbName)).Error; err != nil {
			t.Fatalf("failed to create the test database: %v", err)
		}
		e.DSN = strings.Replace(adminDSN, "dbname=web3test", "dbname="+dbName, 1)
		t.Cleanup(func() {
			if sqlDB, err := e.DB.DB(); err == nil {
				_ = sqlDB.Close()
			}
			_ = admin.Exec(fmt.Sprintf(`DROP DATABASE "%s" WITH (FORCE)`, dbName)).Error
			if s, err := admin.DB(); err == nil {
				_ = s.Close()
			}
		})
		e.DB = mustOpen(t, e.DSN)
	}

	// 1. create tables (init.sql is idempotent, including the t_fund_flow immutability trigger)
	if err := database.EnsureSchema(e.DB, filepath.Join(moduleRoot(), "scripts", "init.sql")); err != nil {
		t.Fatalf("failed to initialize the table schema: %v", err)
	}

	// 2. config (deterministic block mining on the mock chain)
	e.Cfg = testConfig(e.DSN)
	e.Mock = chain.NewMockChain(e.Cfg.Chain.ChainID, 0, e.Cfg.Chain.TokenDecimals)

	// 3. wire services (identical to cmd/server/main.go)
	e.Sys = sysconf.New(e.DB, map[string]string{
		sysconf.KeyConfirmThreshold:      strconv.Itoa(e.Cfg.Chain.ConfirmThreshold),
		sysconf.KeyFinalThreshold:        strconv.Itoa(e.Cfg.Chain.FinalThreshold),
		sysconf.KeyWithdrawSingleLimit:   e.Cfg.Risk.WithdrawSingleLimit,
		sysconf.KeyWithdrawDailyLimit:    e.Cfg.Risk.WithdrawDailyLimit,
		sysconf.KeyPendingTimeoutMinutes: strconv.Itoa(e.Cfg.Gateway.PendingTimeoutMinutes),
	})
	e.Ledger = service.NewLedgerService(e.DB)
	e.WO = service.NewWorkOrderService(e.DB, nil)
	e.Risk = service.NewRiskService(e.DB, e.Cfg, e.Sys)
	e.GW = gateway.New(e.DB, e.Mock, e.Cfg, e.Sys, nil)
	e.Recharge = service.NewRechargeService(e.DB, e.Ledger, e.Risk, e.WO, e.Sys,
		e.Cfg.Chain.ChainID, e.Cfg.Chain.ConfirmThreshold, e.Cfg.Chain.TokenDecimals, e.Cfg.Chain.Contracts.USDC)
	e.Withdraw = service.NewWithdrawService(e.DB, e.Ledger, e.Risk, e.WO, e.GW,
		e.Cfg.Chain.ChainID, e.Cfg.Chain.TokenDecimals)
	e.Settle = service.NewStableSettleService(e.DB, e.Ledger, e.GW, e.WO,
		e.Cfg.Chain.ChainID, e.Cfg.Chain.TokenDecimals)
	e.Rwa = service.NewRwaService(e.DB, e.Ledger, e.Settle, e.GW, e.WO, e.Mock,
		e.Cfg.Chain.ChainID, e.Cfg.Chain.Contracts.RWANFT)
	e.Check = service.NewCheckService(e.DB, e.Mock, e.Cfg, e.Ledger, e.WO, nil)

	// 4. register gateway business callbacks (state machine → business advancement)
	e.GW.RegisterCallback(model.BizTypeWithdraw, e.Withdraw.OnTxStatus)
	e.GW.RegisterCallback(model.BizTypeStableTransfer, e.Settle.OnTxStatus)
	e.GW.RegisterCallback(model.BizTypeStableTransfer, e.Rwa.OnSettleTxStatus)
	e.GW.RegisterCallback(model.BizTypeRwaMint, e.Rwa.OnMintTxStatus)
	e.GW.RegisterCallback(model.BizTypeRwaBurn, e.Rwa.OnBurnTxStatus)

	// 5. seed data (roles/users/blacklist/account balances/sync points; sync the mock-chain hot wallet baseline)
	seed := service.NewSeedService(e.DB, e.Ledger, e.Cfg, e.Mock)
	if err := seed.Run(); err != nil {
		t.Fatalf("failed to seed data: %v", err)
	}

	// 6. indexer (contract-binding registry + sync hook; tests call SyncOnce directly, no polling goroutine)
	e.Idx = indexer.New(e.DB, e.Mock, e.Cfg, e.GW, e.WO, nil)
	hotAddr := u.NormalizeAddress(e.Cfg.Chain.HotWalletAddress)
	e.Idx.Bind(e.Cfg.Chain.Contracts.USDC, indexer.ContractBinding{
		Decimals: e.Cfg.Chain.TokenDecimals,
		Handler: func(lg chain.ChainLog, from, to string, value *big.Int) error {
			if u.NormalizeAddress(to) == hotAddr {
				return e.Recharge.OnDepositEvent(lg.TxHash, uint64(lg.LogIndex), int64(lg.BlockNumber),
					lg.BlockHash, from, to, decimal.NewFromBigInt(value, -e.Cfg.Chain.TokenDecimals))
			}
			return nil
		},
		Reactivate: e.Recharge.ReactivateOrder,
		OnRollback: e.Recharge.RollbackFrom,
	})
	e.Idx.Bind(e.Cfg.Chain.Contracts.RWANFT, indexer.ContractBinding{AsNFT: true})
	e.Idx.SetSyncHook(func(latest int64) error {
		_, err := e.Recharge.UpdateConfirmations(latest)
		return err
	})

	// 7. demo account IDs
	e.User1ID = e.mustAccountID(t, service.DemoUser1Address)
	e.User2ID = e.mustAccountID(t, service.DemoUser2Address)
	e.SpecialID, _ = e.Settle.SpecialAccountID()
	return e
}

// ---- Env helper methods ----

// Sync runs one chain sync round (equivalent to a single indexer poll)
func (e *Env) Sync(t *testing.T) {
	t.Helper()
	if err := e.Idx.SyncOnce(context.Background()); err != nil {
		t.Fatalf("indexer sync failed: %v", err)
	}
}

// Balance queries an account balance (total, frozen)
func (e *Env) Balance(t *testing.T, accountID int64, symbol string) (decimal.Decimal, decimal.Decimal) {
	t.Helper()
	bal, err := e.Ledger.GetBalance(accountID, symbol)
	if err != nil {
		t.Fatalf("failed to query balance: %v", err)
	}
	return bal.TotalBalance, bal.FrozenBalance
}

// Flows queries account fund flows (ascending by ID; empty symbol queries all assets)
func (e *Env) Flows(t *testing.T, accountID int64, symbol string) []model.FundFlow {
	t.Helper()
	var flows []model.FundFlow
	q := e.DB.Where("account_id = ?", accountID)
	if symbol != "" {
		q = q.Where("asset_symbol = ?", symbol)
	}
	if err := q.Order("id ASC").Find(&flows).Error; err != nil {
		t.Fatalf("failed to query flows: %v", err)
	}
	return flows
}

// Count counts rows matching a condition (entity takes a model pointer, query takes a condition)
func (e *Env) Count(t *testing.T, entity interface{}, query string, args ...interface{}) int64 {
	t.Helper()
	var cnt int64
	if err := e.DB.Model(entity).Where(query, args...).Count(&cnt).Error; err != nil {
		t.Fatalf("query failed: %v", err)
	}
	return cnt
}

// RawUSDC converts a business amount to the smallest on-chain unit (USDC 6 decimals)
func (e *Env) RawUSDC(v int64) *big.Int {
	return decimal.NewFromInt(v).Mul(decimal.New(1, e.Cfg.Chain.TokenDecimals)).BigInt()
}

func (e *Env) mustAccountID(t *testing.T, externalID string) int64 {
	t.Helper()
	var acc model.Account
	if err := e.DB.Where("account_type = ? AND external_user_id = ?", model.AccountTypeUser, externalID).First(&acc).Error; err != nil {
		t.Fatalf("failed to query the demo account (%s): %v", externalID, err)
	}
	return acc.ID
}

// ---- internal helpers ----

// testConfig builds a test config equivalent to config.yaml (deterministic block mining on the mock chain)
func testConfig(dsn string) *config.Config {
	cfg := &config.Config{}
	cfg.Database.DSN = dsn
	cfg.Chain.Driver = "mock"
	cfg.Chain.ChainID = 11155111
	cfg.Chain.BlockPollSeconds = 1
	cfg.Chain.SyncBatchBlocks = 50
	cfg.Chain.ConfirmThreshold = 3
	cfg.Chain.FinalThreshold = 6
	cfg.Chain.TokenDecimals = 6
	cfg.Chain.HotWalletAddress = "0x1111111111111111111111111111111111111111"
	cfg.Chain.StableWalletAddress = "0x2222222222222222222222222222222222222222"
	cfg.Chain.Contracts.USDC = "0x3333333333333333333333333333333333333333"
	cfg.Chain.Contracts.RWANFT = "0x4444444444444444444444444444444444444444"
	cfg.Risk.WithdrawSingleLimit = "10000"
	cfg.Risk.WithdrawDailyLimit = "100000"
	cfg.Gateway.PendingTimeoutMinutes = 2
	cfg.Gateway.GasLimit = 210000
	cfg.Gateway.GasPriceWei = "2000000000"
	cfg.SeedDemo = true
	return cfg
}

// resetSchema external-DB mode: drops all tables and trigger functions for the caller to rebuild
func resetSchema(t *testing.T, db *gorm.DB) {
	t.Helper()
	tables := []string{
		"t_work_order", "t_check_record", "t_stablecoin_settle_order",
		"t_rwa_redeem_apply", "t_rwa_token_issue", "t_rwa_asset",
		"t_withdraw_order", "t_recharge_order", "t_account_snapshot",
		"t_fund_flow", "t_account_balance", "t_account",
		"t_chain_broadcast_tx", "t_chain_event_raw", "t_chain_sync_point",
		"t_address_blacklist", "t_sys_user", "t_sys_role",
	}
	for _, tb := range tables {
		if err := db.Exec("DROP TABLE IF EXISTS " + tb + " CASCADE").Error; err != nil {
			t.Fatalf("failed to drop table %s: %v", tb, err)
		}
	}
	if err := db.Exec("DROP FUNCTION IF EXISTS forbid_fund_flow_change() CASCADE").Error; err != nil {
		t.Fatalf("failed to drop the trigger function: %v", err)
	}
}

func mustOpen(t *testing.T, dsn string) *gorm.DB {
	t.Helper()
	db, err := database.Open(testConfig(dsn))
	if err != nil {
		t.Fatalf("failed to connect to the database: %v", err)
	}
	return db
}

// moduleRoot locates the module root (directory containing go.mod) upward from the current working directory
func moduleRoot() string {
	dir, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			panic("module root (go.mod) not found")
		}
		dir = parent
	}
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

func randName() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
