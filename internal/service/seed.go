package service

import (
	"errors"
	"fmt"
	"log"

	"github.com/shopspring/decimal"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"web3-asset-platform/internal/chain"
	"web3-asset-platform/internal/config"
	"web3-asset-platform/internal/model"
	"web3-asset-platform/internal/pkg/u"
)

// Demo user deposit addresses (also used as t_account.external_user_id, the matching key for deposit crediting)
const (
	DemoUser1Address = "0xa111111111111111111111111111111111111111"
	DemoUser2Address = "0xb222222222222222222222222222222222222222"
	DemoBlackAddress = "0x9999999999999999999999999999999999999999"
)

// SeedService initializes seed data (idempotent, safe to run repeatedly)
type SeedService struct {
	db     *gorm.DB
	ledger *LedgerService
	cfg    *config.Config
	client chain.Client
	mock   chain.MockController
}

// NewSeedService constructs the service; when mock is non-nil it also seeds the mock chain balances so reconciliation starts balanced
func NewSeedService(db *gorm.DB, ledger *LedgerService, cfg *config.Config, client chain.Client) *SeedService {
	var mc chain.MockController
	if m, ok := client.(*chain.MockChain); ok {
		mc = m
	}
	return &SeedService{db: db, ledger: ledger, cfg: cfg, client: client, mock: mc}
}

// Run performs all seed initialization
func (s *SeedService) Run() error {
	if s.cfg.Chain.Driver != "mock" && s.mock != nil {
		s.mock = nil
	}
	if err := s.seedRoles(); err != nil {
		return err
	}
	if err := s.seedUsers(); err != nil {
		return err
	}
	if err := s.seedBlacklist(); err != nil {
		return err
	}
	if err := s.seedAccounts(); err != nil {
		return err
	}
	return s.seedSyncPoints()
}

func (s *SeedService) seedRoles() error {
	roles := []model.SysRole{
		{RoleCode: model.RoleAdmin, RoleName: "System Administrator", Description: "RBAC permission management and system parameter configuration"},
		{RoleCode: model.RoleOperator, RoleName: "Platform Operations", Description: "RWA asset data entry, certificate issuance requests, and viewing business documents"},
		{RoleCode: model.RoleAccountant, RoleName: "Fund Accountant", Description: "Reconciliation execution, discrepancy work order handling, ledger review, and fund adjustment approval"},
		{RoleCode: model.RoleRisk, RoleName: "Risk Specialist", Description: "Address blacklists/whitelists, risk thresholds, and large deposit/withdrawal review"},
	}
	for _, r := range roles {
		var cnt int64
		s.db.Model(&model.SysRole{}).Where("role_code = ?", r.RoleCode).Count(&cnt)
		if cnt == 0 {
			r.ID = 0
			if err := s.db.Create(&r).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *SeedService) seedUsers() error {
	hash, err := bcrypt.GenerateFromPassword([]byte("123456"), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	users := []model.SysUser{
		{Username: "admin", RealName: "System Administrator", RoleCode: model.RoleAdmin},
		{Username: "operator", RealName: "Platform Operations", RoleCode: model.RoleOperator},
		{Username: "accountant", RealName: "Fund Accountant", RoleCode: model.RoleAccountant},
		{Username: "risk", RealName: "Risk Specialist", RoleCode: model.RoleRisk},
	}
	for _, usr := range users {
		var cnt int64
		s.db.Model(&model.SysUser{}).Where("username = ?", usr.Username).Count(&cnt)
		if cnt == 0 {
			usr.ID = 0
			usr.PasswordHash = string(hash)
			usr.Enable = true
			if err := s.db.Create(&usr).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *SeedService) seedBlacklist() error {
	var cnt int64
	s.db.Model(&model.AddressBlacklist{}).Where("address = ?", DemoBlackAddress).Count(&cnt)
	if cnt == 0 {
		entry := model.AddressBlacklist{
			ChainID:    s.cfg.Chain.ChainID,
			Address:    u.NormalizeAddress(DemoBlackAddress),
			RiskTag:    model.RiskTagBlack,
			Remark:     "Demo blacklisted address: deposits from this address are intercepted, and withdrawals targeting it are rejected",
			OperatorID: 1,
		}
		if err := s.db.Create(&entry).Error; err != nil {
			return err
		}
	}
	return nil
}

func (s *SeedService) seedAccounts() error {
	type accDef struct {
		typ  string
		ext  string
		memo string
		seed decimal.Decimal // initial USDC balance (0 means skip seeding)
	}
	defs := []accDef{
		{model.AccountTypeUser, DemoUser1Address, "Demo user 1 (deposit address = external_user_id)", decimal.NewFromInt(10000)},
		{model.AccountTypeUser, DemoUser2Address, "Demo user 2 (deposit address = external_user_id)", decimal.NewFromInt(5000)},
		{model.AccountTypePlatformHot, "", "Platform hot wallet account", decimal.Zero},
		{model.AccountTypeRwaSpecial, "", "RWA asset dedicated account", decimal.Zero},
		{model.AccountTypeStableSpecial, "", "Stablecoin settlement dedicated account", decimal.NewFromInt(100000)},
	}
	var userLiability decimal.Decimal = zero
	for _, d := range defs {
		var acc model.Account
		err := s.db.Where("account_type = ?", d.typ).
			Where("external_user_id = ?", d.ext).First(&acc).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			acc = model.Account{AccountType: d.typ, ExternalUserID: d.ext, Memo: d.memo}
			if err := s.db.Create(&acc).Error; err != nil {
				return err
			}
			log.Printf("[seed] account created type=%s id=%d", d.typ, acc.ID)
		} else if err != nil {
			return err
		}
		if !d.seed.IsZero() {
			// Initial fund crediting (idempotent: skipped when flows already exist)
			var cnt int64
			s.db.Model(&model.FundFlow{}).
				Where("account_id = ? AND biz_type = ?", acc.ID, "SEED").Count(&cnt)
			if cnt == 0 {
				err = s.db.Transaction(func(tx *gorm.DB) error {
					return s.ledger.Credit(tx, FlowParam{
						AccountID:   acc.ID,
						AssetSymbol: model.AssetUSDC,
						Amount:      d.seed,
						FlowType:    model.FlowTypeRecharge,
						BizType:     "SEED",
						BizID:       acc.ID,
						Remark:      "Initial seed fund crediting",
					})
				})
				if err != nil {
					return err
				}
				if d.typ == model.AccountTypeUser {
					userLiability = userLiability.Add(d.seed)
				}
				if d.typ == model.AccountTypeStableSpecial {
					// Sync the mock on-chain special account balance (keeps the initial reconciliation balanced)
					if s.mock != nil {
						s.mock.(*chain.MockChain).SeedBalance(
							s.cfg.Chain.Contracts.USDC, s.cfg.Chain.StableWalletAddress,
							d.seed.Mul(decimal.New(1, s.cfg.Chain.TokenDecimals)).BigInt())
					}
				}
			}
		}
	}
	// Mock on-chain hot wallet balance = total user liabilities (baseline of the real on-chain balance)
	if s.mock != nil && !userLiability.IsZero() {
		mc := s.mock.(*chain.MockChain)
		_ = mc
		mc.SeedBalance(s.cfg.Chain.Contracts.USDC, s.cfg.Chain.HotWalletAddress,
			userLiability.Mul(decimal.New(1, s.cfg.Chain.TokenDecimals)).BigInt())
	}
	return nil
}

func (s *SeedService) seedSyncPoints() error {
	contracts := []string{s.cfg.Chain.Contracts.USDC, s.cfg.Chain.Contracts.RWANFT}
	for _, c := range contracts {
		var cnt int64
		s.db.Model(&model.ChainSyncPoint{}).
			Where("chain_id = ? AND contract_address = ?", s.cfg.Chain.ChainID, u.NormalizeAddress(c)).Count(&cnt)
		if cnt == 0 {
			// LastSyncedBlock=-1: the first sync round scans from genesis block 0 (the first Hardhat deployment/mint sits in block 0 and must not be skipped)
			sp := model.ChainSyncPoint{
				ChainID:         s.cfg.Chain.ChainID,
				ContractAddress: u.NormalizeAddress(c),
				LastSyncedBlock: -1,
			}
			if err := s.db.Create(&sp).Error; err != nil {
				return fmt.Errorf("failed to initialize sync position: %w", err)
			}
		}
	}
	return nil
}
