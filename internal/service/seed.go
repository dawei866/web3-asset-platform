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

// 演示用户充值地址（同时也是 t_account.external_user_id，充值归账匹配依据）
const (
	DemoUser1Address = "0xa111111111111111111111111111111111111111"
	DemoUser2Address = "0xb222222222222222222222222222222222222222"
	DemoBlackAddress = "0x9999999999999999999999999999999999999999"
)

// SeedService 初始化种子数据（幂等，可重复执行）
type SeedService struct {
	db     *gorm.DB
	ledger *LedgerService
	cfg    *config.Config
	client chain.Client
	mock   chain.MockController
}

// NewSeedService 构造；mock 非 nil 时同步初始化模拟链余额，保证对账初始平账
func NewSeedService(db *gorm.DB, ledger *LedgerService, cfg *config.Config, client chain.Client) *SeedService {
	var mc chain.MockController
	if m, ok := client.(*chain.MockChain); ok {
		mc = m
	}
	return &SeedService{db: db, ledger: ledger, cfg: cfg, client: client, mock: mc}
}

// Run 执行全部种子初始化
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
		{RoleCode: model.RoleAdmin, RoleName: "系统管理员", Description: "RBAC权限管理、系统参数配置"},
		{RoleCode: model.RoleOperator, RoleName: "平台运营", Description: "RWA资产录入、凭证发行申请、查看业务单据"},
		{RoleCode: model.RoleAccountant, RoleName: "资金会计", Description: "对账执行、差异工单处理、台账复核、资金调账审批"},
		{RoleCode: model.RoleRisk, RoleName: "风控专员", Description: "地址黑白名单、风控阈值、大额充提审核"},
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
		{Username: "admin", RealName: "系统管理员", RoleCode: model.RoleAdmin},
		{Username: "operator", RealName: "平台运营", RoleCode: model.RoleOperator},
		{Username: "accountant", RealName: "资金会计", RoleCode: model.RoleAccountant},
		{Username: "risk", RealName: "风控专员", RoleCode: model.RoleRisk},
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
			Remark:     "演示黑名单地址：该地址充值将被拦截、提现目标命中将被拒绝",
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
		typ    string
		ext    string
		memo   string
		seed   decimal.Decimal // USDC 初始余额（0表示不初始化）
	}
	defs := []accDef{
		{model.AccountTypeUser, DemoUser1Address, "演示用户1(充值地址=external_user_id)", decimal.NewFromInt(10000)},
		{model.AccountTypeUser, DemoUser2Address, "演示用户2(充值地址=external_user_id)", decimal.NewFromInt(5000)},
		{model.AccountTypePlatformHot, "", "平台热钱包账户", decimal.Zero},
		{model.AccountTypeRwaSpecial, "", "RWA资产专户", decimal.Zero},
		{model.AccountTypeStableSpecial, "", "稳定币结算专户", decimal.NewFromInt(100000)},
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
			log.Printf("[seed] 账户已创建 type=%s id=%d", d.typ, acc.ID)
		} else if err != nil {
			return err
		}
		if !d.seed.IsZero() {
			// 初始资金入账（幂等：已有流水则跳过）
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
						Remark:      "初始种子资金入账",
					})
				})
				if err != nil {
					return err
				}
				if d.typ == model.AccountTypeUser {
					userLiability = userLiability.Add(d.seed)
				}
				if d.typ == model.AccountTypeStableSpecial {
					// 同步mock链上专户余额（保证初始对账平账）
					if s.mock != nil {
						s.mock.(*chain.MockChain).SeedBalance(
							s.cfg.Chain.Contracts.USDC, s.cfg.Chain.StableWalletAddress,
							d.seed.Mul(decimal.New(1, s.cfg.Chain.TokenDecimals)).BigInt())
					}
				}
			}
		}
	}
	// mock链上热钱包余额 = 用户负债总和（链上真实余额基线）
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
			// LastSyncedBlock=-1：首轮同步从创世块 0 起扫（Hardhat 首笔部署/铸造在块0，不可跳过）
			sp := model.ChainSyncPoint{
				ChainID:         s.cfg.Chain.ChainID,
				ContractAddress: u.NormalizeAddress(c),
				LastSyncedBlock: -1,
			}
			if err := s.db.Create(&sp).Error; err != nil {
				return fmt.Errorf("初始化同步位点失败: %w", err)
			}
		}
	}
	return nil
}
