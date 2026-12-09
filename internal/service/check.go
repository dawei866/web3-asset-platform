package service

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"

	"web3-asset-platform/internal/chain"
	"web3-asset-platform/internal/config"
	"web3-asset-platform/internal/model"
	"web3-asset-platform/internal/pkg/e"
	"web3-asset-platform/internal/pkg/notify"
	"web3-asset-platform/internal/pkg/u"
)

// Dimension 对账维度声明：新业务向对账中心注册（业务接入点，不改底座代码）
type Dimension struct {
	Type   string // 维度类型（如 CEX_WALLET/STABLE_SPECIAL/RWA 或业务自定义）
	Desc   string // 维度描述（告警/工单文案）
	Chain  func(ctx context.Context) (decimal.Decimal, error) // 链上侧取数（可信源；ctx 由 Run 透传）
	Ledger func() (decimal.Decimal, error)                    // 台账侧取数
}

// CheckService 对账中心：多维度对账引擎（维度注册制）
type CheckService struct {
	db       *gorm.DB
	client   chain.Client
	cfg      *config.Config
	ledger   *LedgerService
	wo       *WorkOrderService
	notifier notify.Notifier
	mu       sync.RWMutex
	dims     map[string]Dimension // 已注册对账维度
}

// NewCheckService 构造：默认注册内置三维度（CEX托管钱包/稳定币专户/RWA凭证）
func NewCheckService(db *gorm.DB, client chain.Client, cfg *config.Config,
	ledger *LedgerService, wo *WorkOrderService, notifier notify.Notifier) *CheckService {
	if notifier == nil {
		notifier = notify.LoggerNotifier{}
	}
	s := &CheckService{db: db, client: client, cfg: cfg, ledger: ledger, wo: wo,
		notifier: notifier, dims: map[string]Dimension{}}
	s.registerBuiltins()
	return s
}

// Register 注册对账维度（业务接入点）
func (s *CheckService) Register(d Dimension) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dims[d.Type] = d
}

// dimension 查询维度
func (s *CheckService) dimension(t string) (Dimension, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	d, ok := s.dims[t]
	return d, ok
}

// dimensionList 维度清单（RunAll 遍历）
func (s *CheckService) dimensionList() []Dimension {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Dimension, 0, len(s.dims))
	for _, d := range s.dims {
		out = append(out, d)
	}
	return out
}

// registerBuiltins 注册内置对账维度（示例业务：CEX/稳定币/RWA）
func (s *CheckService) registerBuiltins() {
	// 1. CEX托管钱包：链上热钱包余额 vs 用户负债总和
	s.Register(Dimension{
		Type: model.CheckTypeCexWallet,
		Desc: "CEX托管钱包(链上热钱包 vs 用户负债总和)",
		Chain: func(ctx context.Context) (decimal.Decimal, error) {
			v, err := s.client.ERC20BalanceOf(ctx, s.cfg.Chain.Contracts.USDC, s.cfg.Chain.HotWalletAddress)
			if err != nil {
				return decimal.Zero, err
			}
			return decimal.NewFromBigInt(v, -s.cfg.Chain.TokenDecimals), nil
		},
		Ledger: func() (decimal.Decimal, error) { return s.ledger.SumUserBalances(model.AssetUSDC) },
	})
	// 2. 稳定币结算专户：链上专户余额 vs 台账专户余额
	s.Register(Dimension{
		Type: model.CheckTypeStableSpecial,
		Desc: "稳定币结算专户(链上专户 vs 台账专户)",
		Chain: func(ctx context.Context) (decimal.Decimal, error) {
			addr := s.cfg.Chain.StableWalletAddress
			if addr == "" {
				return decimal.Zero, fmt.Errorf("未配置稳定币专户地址")
			}
			v, err := s.client.ERC20BalanceOf(ctx, s.cfg.Chain.Contracts.USDC, addr)
			if err != nil {
				return decimal.Zero, err
			}
			return decimal.NewFromBigInt(v, -s.cfg.Chain.TokenDecimals), nil
		},
		Ledger: func() (decimal.Decimal, error) {
			return s.ledger.SumAccountBalances(model.AssetUSDC, model.AccountTypeStableSpecial)
		},
	})
	// 3. RWA凭证：链上totalSupply vs 台账凭证份额
	s.Register(Dimension{
		Type: model.CheckTypeRwa,
		Desc: "RWA凭证(链上totalSupply vs 台账份额)",
		Chain: func(ctx context.Context) (decimal.Decimal, error) {
			v, err := s.client.NFTTotalSupply(ctx, s.cfg.Chain.Contracts.RWANFT)
			if err != nil {
				return decimal.Zero, err
			}
			return decimal.NewFromBigInt(v, 0), nil
		},
		Ledger: func() (decimal.Decimal, error) { return s.ledger.SumAssetBalances(model.AssetRwaNft) },
	})
}

// Run 执行一次对账（按维度类型）：链上 vs 台账 → 落对账记录 → 不平生成差异工单 + 告警外发
func (s *CheckService) Run(ctx context.Context, checkType string) (model.CheckRecord, error) {
	d, ok := s.dimension(checkType)
	if !ok {
		return model.CheckRecord{}, e.Newf(e.CodeParamError, "未注册的对账维度: %s", checkType)
	}
	chainBal, err := d.Chain(ctx)
	if err != nil {
		return model.CheckRecord{}, e.Newf(e.CodeChainError, "链上取数失败: %v", err)
	}
	ledgerBal, err := d.Ledger()
	if err != nil {
		return model.CheckRecord{}, e.Newf(e.CodeLedgerError, "台账取数失败: %v", err)
	}
	result := compareBalance(chainBal, ledgerBal)
	rec := model.CheckRecord{
		CheckNo:       u.GenOrderNo(u.PrefixCheck),
		CheckType:     checkType,
		CheckTime:     time.Now(),
		ChainBalance:  chainBal,
		LedgerBalance: ledgerBal,
		CheckResult:   result,
	}
	if err := s.db.Create(&rec).Error; err != nil {
		return model.CheckRecord{}, err
	}
	// 不平：生成资金差异工单（禁止系统自动调账）+ 告警外发
	if result != model.CheckResultEqual {
		desc := fmt.Sprintf("对账不平[%s] 维度=%s 链上=%s 台账=%s 结果=%s，请人工核查",
			d.Desc, checkType, chainBal.String(), ledgerBal.String(), result)
		_, _ = s.wo.Create(0, CreateParam{
			WorkType:    model.WorkTypeFundDiff,
			BizType:     "CHECK_RECORD",
			Description: desc,
		})
		s.notifier.Notify("对账差异告警", desc)
	}
	return rec, nil
}

// RunAll 执行全部已注册维度的对账
func (s *CheckService) RunAll(ctx context.Context) ([]model.CheckRecord, error) {
	var records []model.CheckRecord
	for _, d := range s.dimensionList() {
		rec, err := s.Run(ctx, d.Type)
		if err != nil {
			log.Printf("[check][告警] 对账维度 %s 执行失败: %v", d.Type, err)
			continue
		}
		records = append(records, rec)
	}
	return records, nil
}

// compareBalance 对账结果判定：平账 / 单边账 / 金额不符
func compareBalance(chainBal, ledgerBal decimal.Decimal) string {
	chainZero := chainBal.IsZero()
	ledgerZero := ledgerBal.IsZero()
	if chainZero != ledgerZero {
		return model.CheckResultSideAccount
	}
	if !chainZero && !chainBal.Equal(ledgerBal) {
		return model.CheckResultAmountNotMatch
	}
	return model.CheckResultEqual
}

// List 对账记录分页（可按维度类型过滤）
func (s *CheckService) List(checkType string, page, size int) (int64, []model.CheckRecord, error) {
	q := s.db.Model(&model.CheckRecord{})
	if checkType != "" {
		q = q.Where("check_type = ?", checkType)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return 0, nil, err
	}
	var list []model.CheckRecord
	err := q.Order("id DESC").Offset((page - 1) * size).Limit(size).Find(&list).Error
	return total, list, err
}

// Get 单条对账记录
func (s *CheckService) Get(id int64) (model.CheckRecord, error) {
	var rec model.CheckRecord
	err := s.db.Where("id = ?", id).First(&rec).Error
	return rec, err
}
