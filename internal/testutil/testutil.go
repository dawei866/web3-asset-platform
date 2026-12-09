// Package testutil 集成测试基础设施：
//   - 内置嵌入式 PostgreSQL（embedded-postgres），本机无需安装数据库即可跑全部集成测试；
//     亦可用环境变量 TEST_DATABASE_DSN 指向外部 PG（共享库模式，用例间重置表结构）
//   - 每个测试用例获得独立数据库 + 与 cmd/server/main.go 完全一致的服务装配图
//   - MockChain autoMine=0：区块推进由测试显式控制，保证确定性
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
	externalDSN string // TEST_DATABASE_DSN 提供时的外部库模式
	adminDSN    string // 嵌入式模式下的管理连接（建库/删库）
	pgInstance  *embeddedpostgres.EmbeddedPostgres
	pgDataDir   string
	stopOnce    sync.Once
)

// Run TestMain 入口：启动/停止嵌入式 PostgreSQL，返回测试退出码
func Run(m *testing.M) int {
	externalDSN = strings.TrimSpace(os.Getenv("TEST_DATABASE_DSN"))
	if externalDSN != "" {
		fmt.Println("[testutil] 使用外部数据库 TEST_DATABASE_DSN 模式")
		return m.Run()
	}

	port, err := freePort()
	if err != nil {
		fmt.Fprintf(os.Stderr, "[testutil] 获取空闲端口失败: %v\n", err)
		return 1
	}
	pgDataDir = filepath.Join(os.TempDir(), fmt.Sprintf("web3pg-it-%d", port))
	_ = os.RemoveAll(pgDataDir)

	cfg := embeddedpostgres.DefaultConfig().
		Version(embeddedpostgres.V16). // PG18.x Windows二进制post-bootstrap阶段崩溃(0xC0000005)，16.9稳定
		Port(uint32(port)).
		Username("postgres").
		Password("postgres").
		Database("web3test").
		DataPath(pgDataDir).
		Locale("C").    // 中文Windows默认GBK区域会导致initdb子进程崩溃
		Encoding("UTF8").
		StartTimeout(5 * time.Minute) // 首次运行包含二进制下载
	pgInstance = embeddedpostgres.NewDatabase(cfg)
	if err := pgInstance.Start(); err != nil {
		_ = pgInstance.Stop()
		_ = os.RemoveAll(pgDataDir)
		fmt.Fprintf(os.Stderr, "[testutil] 启动嵌入式 PostgreSQL 失败: %v\n"+
			"（提示：Windows 需 Microsoft Visual C++ 2013+ 运行库；也可设置 TEST_DATABASE_DSN 指向外部PG）\n", err)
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

// Env 单个测试用例的完整运行环境（独立数据库 + 全部服务）
type Env struct {
	Cfg      *config.Config
	DSN      string
	DB       *gorm.DB
	Sys      *sysconf.Store
	Mock     *chain.MockChain
	Ledger   *service.LedgerService
	Risk     *service.RiskService
	WO       *service.WorkOrderService
	GW       *gateway.Gateway
	Recharge *service.RechargeService
	Withdraw *service.WithdrawService
	Settle   *service.StableSettleService
	Rwa      *service.RwaService
	Check    *service.CheckService
	Idx      *indexer.Indexer
	User1ID  int64 // 演示用户1（初始 10000 USDC）
	User2ID  int64 // 演示用户2（初始 5000 USDC）
	SpecialID int64 // 稳定币结算专户（初始 100000 USDC）
}

// New 为单个测试构建独立环境：独立建库 → 建表（含流水防改触发器）→ 种子数据 → 服务装配
func New(t *testing.T) *Env {
	t.Helper()
	e := &Env{}

	if externalDSN != "" {
		e.DSN = externalDSN
		e.DB = mustOpen(t, e.DSN)
		resetSchema(t, e.DB) // 共享库模式：清空重建保证用例隔离
	} else {
		if adminDSN == "" {
			t.Fatal("测试数据库未初始化（请确保 TestMain 调用 testutil.Run）")
		}
		admin := mustOpen(t, adminDSN)
		dbName := "it_" + randName()
		if err := admin.Exec(fmt.Sprintf(`CREATE DATABASE "%s"`, dbName)).Error; err != nil {
			t.Fatalf("创建测试数据库失败: %v", err)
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

	// 1. 建表（init.sql 幂等，含 t_fund_flow 防改触发器）
	if err := database.EnsureSchema(e.DB, filepath.Join(moduleRoot(), "scripts", "init.sql")); err != nil {
		t.Fatalf("初始化表结构失败: %v", err)
	}

	// 2. 配置（mock链确定性出块）
	e.Cfg = testConfig(e.DSN)
	e.Mock = chain.NewMockChain(e.Cfg.Chain.ChainID, 0, e.Cfg.Chain.TokenDecimals)

	// 3. 服务装配（与 cmd/server/main.go 保持一致）
	e.Sys = sysconf.New(e.DB, map[string]string{
		sysconf.KeyConfirmThreshold:      strconv.Itoa(e.Cfg.Chain.ConfirmThreshold),
		sysconf.KeyFinalThreshold:        strconv.Itoa(e.Cfg.Chain.FinalThreshold),
		sysconf.KeyWithdrawSingleLimit:   e.Cfg.Risk.WithdrawSingleLimit,
		sysconf.KeyWithdrawDailyLimit:     e.Cfg.Risk.WithdrawDailyLimit,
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

	// 4. 交易网关业务回调注册（状态机 → 业务推进）
	e.GW.RegisterCallback(model.BizTypeWithdraw, e.Withdraw.OnTxStatus)
	e.GW.RegisterCallback(model.BizTypeStableTransfer, e.Settle.OnTxStatus)
	e.GW.RegisterCallback(model.BizTypeStableTransfer, e.Rwa.OnSettleTxStatus)
	e.GW.RegisterCallback(model.BizTypeRwaMint, e.Rwa.OnMintTxStatus)
	e.GW.RegisterCallback(model.BizTypeRwaBurn, e.Rwa.OnBurnTxStatus)

	// 5. 种子数据（角色/用户/黑名单/账户余额/同步位点；mock链同步热钱包基线）
	seed := service.NewSeedService(e.DB, e.Ledger, e.Cfg, e.Mock)
	if err := seed.Run(); err != nil {
		t.Fatalf("初始化种子数据失败: %v", err)
	}

	// 6. 索引器（合约绑定注册制 + 同步钩子；测试直接调用 SyncOnce，不启动轮询协程）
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

	// 7. 演示账户ID
	e.User1ID = e.mustAccountID(t, service.DemoUser1Address)
	e.User2ID = e.mustAccountID(t, service.DemoUser2Address)
	e.SpecialID, _ = e.Settle.SpecialAccountID()
	return e
}

// ---- Env 辅助方法 ----

// Sync 执行一轮链同步（等价于索引器单次轮询）
func (e *Env) Sync(t *testing.T) {
	t.Helper()
	if err := e.Idx.SyncOnce(context.Background()); err != nil {
		t.Fatalf("索引器同步失败: %v", err)
	}
}

// Balance 查询账户余额（total, frozen）
func (e *Env) Balance(t *testing.T, accountID int64, symbol string) (decimal.Decimal, decimal.Decimal) {
	t.Helper()
	bal, err := e.Ledger.GetBalance(accountID, symbol)
	if err != nil {
		t.Fatalf("查询余额失败: %v", err)
	}
	return bal.TotalBalance, bal.FrozenBalance
}

// Flows 查询账户资金流水（按ID升序；symbol 为空查全部资产）
func (e *Env) Flows(t *testing.T, accountID int64, symbol string) []model.FundFlow {
	t.Helper()
	var flows []model.FundFlow
	q := e.DB.Where("account_id = ?", accountID)
	if symbol != "" {
		q = q.Where("asset_symbol = ?", symbol)
	}
	if err := q.Order("id ASC").Find(&flows).Error; err != nil {
		t.Fatalf("查询流水失败: %v", err)
	}
	return flows
}

// Count 条件计数（entity 传模型指针，query 传条件）
func (e *Env) Count(t *testing.T, entity interface{}, query string, args ...interface{}) int64 {
	t.Helper()
	var cnt int64
	if err := e.DB.Model(entity).Where(query, args...).Count(&cnt).Error; err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	return cnt
}

// RawUSDC 业务金额 → 链上最小单位（USDC 6位精度）
func (e *Env) RawUSDC(v int64) *big.Int {
	return decimal.NewFromInt(v).Mul(decimal.New(1, e.Cfg.Chain.TokenDecimals)).BigInt()
}

func (e *Env) mustAccountID(t *testing.T, externalID string) int64 {
	t.Helper()
	var acc model.Account
	if err := e.DB.Where("account_type = ? AND external_user_id = ?", model.AccountTypeUser, externalID).First(&acc).Error; err != nil {
		t.Fatalf("查询演示账户失败(%s): %v", externalID, err)
	}
	return acc.ID
}

// ---- 内部辅助 ----

// testConfig 构建与 config.yaml 等价的测试配置（mock链确定性出块）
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

// resetSchema 外部库模式：清空全部表与触发器函数后由调用方重建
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
			t.Fatalf("清理表 %s 失败: %v", tb, err)
		}
	}
	if err := db.Exec("DROP FUNCTION IF EXISTS forbid_fund_flow_change() CASCADE").Error; err != nil {
		t.Fatalf("清理触发器函数失败: %v", err)
	}
}

func mustOpen(t *testing.T, dsn string) *gorm.DB {
	t.Helper()
	db, err := database.Open(testConfig(dsn))
	if err != nil {
		t.Fatalf("连接数据库失败: %v", err)
	}
	return db
}

// moduleRoot 从当前工作目录向上定位模块根（go.mod 所在目录）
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
			panic("未找到模块根目录（go.mod）")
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
