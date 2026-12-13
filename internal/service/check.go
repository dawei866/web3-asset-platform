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

// Dimension declares a reconciliation dimension: new business lines register with the reconciliation center (integration point, no core changes needed)
type Dimension struct {
	Type   string                                             // Dimension type (e.g., CEX_WALLET/STABLE_SPECIAL/RWA or business-defined)
	Desc   string                                             // Dimension description (used in alerts/work orders)
	Chain  func(ctx context.Context) (decimal.Decimal, error) // On-chain side data source (trusted; ctx passed through by Run)
	Ledger func() (decimal.Decimal, error)                    // Ledger side data source
}

// CheckService is the reconciliation center: a multi-dimension reconciliation engine (dimension registration model)
type CheckService struct {
	db       *gorm.DB
	client   chain.Client
	cfg      *config.Config
	ledger   *LedgerService
	wo       *WorkOrderService
	notifier notify.Notifier
	mu       sync.RWMutex
	dims     map[string]Dimension // Registered reconciliation dimensions
}

// NewCheckService constructs the service and registers three built-in dimensions by default (CEX custody wallet/stablecoin special account/RWA certificate)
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

// Register registers a reconciliation dimension (business integration point)
func (s *CheckService) Register(d Dimension) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dims[d.Type] = d
}

// dimension looks up a registered dimension
func (s *CheckService) dimension(t string) (Dimension, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	d, ok := s.dims[t]
	return d, ok
}

// dimensionList returns all registered dimensions (iterated by RunAll)
func (s *CheckService) dimensionList() []Dimension {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Dimension, 0, len(s.dims))
	for _, d := range s.dims {
		out = append(out, d)
	}
	return out
}

// registerBuiltins registers the built-in reconciliation dimensions (sample businesses: CEX/stablecoin/RWA)
func (s *CheckService) registerBuiltins() {
	// 1. CEX custody wallet: on-chain hot wallet balance vs total user liabilities
	s.Register(Dimension{
		Type: model.CheckTypeCexWallet,
		Desc: "CEX Custody Wallet (on-chain hot wallet vs total user liabilities)",
		Chain: func(ctx context.Context) (decimal.Decimal, error) {
			v, err := s.client.ERC20BalanceOf(ctx, s.cfg.Chain.Contracts.USDC, s.cfg.Chain.HotWalletAddress)
			if err != nil {
				return decimal.Zero, err
			}
			return decimal.NewFromBigInt(v, -s.cfg.Chain.TokenDecimals), nil
		},
		Ledger: func() (decimal.Decimal, error) { return s.ledger.SumUserBalances(model.AssetUSDC) },
	})
	// 2. Stablecoin settlement special account: on-chain special account balance vs ledger special account balance
	s.Register(Dimension{
		Type: model.CheckTypeStableSpecial,
		Desc: "Stablecoin Settlement Special Account (on-chain account vs ledger account)",
		Chain: func(ctx context.Context) (decimal.Decimal, error) {
			addr := s.cfg.Chain.StableWalletAddress
			if addr == "" {
				return decimal.Zero, fmt.Errorf("stablecoin special account address is not configured")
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
	// 3. RWA certificates: on-chain totalSupply vs ledger certificate shares
	s.Register(Dimension{
		Type: model.CheckTypeRwa,
		Desc: "RWA Certificates (on-chain totalSupply vs ledger shares)",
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

// Run performs one reconciliation pass for the given dimension type: on-chain vs ledger → persists a check record → creates a discrepancy work order and sends an alert when unbalanced
func (s *CheckService) Run(ctx context.Context, checkType string) (model.CheckRecord, error) {
	d, ok := s.dimension(checkType)
	if !ok {
		return model.CheckRecord{}, e.Newf(e.CodeParamError, "unregistered reconciliation dimension: %s", checkType)
	}
	chainBal, err := d.Chain(ctx)
	if err != nil {
		return model.CheckRecord{}, e.Newf(e.CodeChainError, "failed to fetch on-chain balance: %v", err)
	}
	ledgerBal, err := d.Ledger()
	if err != nil {
		return model.CheckRecord{}, e.Newf(e.CodeLedgerError, "failed to fetch ledger balance: %v", err)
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
	// Unbalanced: create a fund discrepancy work order (automatic adjustment is forbidden) and send an alert
	if result != model.CheckResultEqual {
		desc := fmt.Sprintf("Reconciliation mismatch [%s] dimension=%s on-chain=%s ledger=%s result=%s, manual review required",
			d.Desc, checkType, chainBal.String(), ledgerBal.String(), result)
		_, _ = s.wo.Create(0, CreateParam{
			WorkType:    model.WorkTypeFundDiff,
			BizType:     "CHECK_RECORD",
			Description: desc,
		})
		s.notifier.Notify("Reconciliation discrepancy alert", desc)
	}
	return rec, nil
}

// RunAll runs reconciliation for all registered dimensions
func (s *CheckService) RunAll(ctx context.Context) ([]model.CheckRecord, error) {
	var records []model.CheckRecord
	for _, d := range s.dimensionList() {
		rec, err := s.Run(ctx, d.Type)
		if err != nil {
			log.Printf("[check][alert] reconciliation dimension %s failed: %v", d.Type, err)
			continue
		}
		records = append(records, rec)
	}
	return records, nil
}

// compareBalance determines the check result: balanced / one-sided account / amount mismatch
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

// List returns check records with pagination (filterable by dimension type)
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

// Get returns a single check record
func (s *CheckService) Get(id int64) (model.CheckRecord, error) {
	var rec model.CheckRecord
	err := s.db.Where("id = ?", id).First(&rec).Error
	return rec, err
}
