package service

import (
	"time"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"web3-asset-platform/internal/config"
	"web3-asset-platform/internal/model"
	"web3-asset-platform/internal/pkg/e"
	"web3-asset-platform/internal/pkg/sysconf"
	"web3-asset-platform/internal/pkg/u"
)

// RiskService is the risk control center: address blacklist/whitelist (with risk tags) + withdrawal limits
type RiskService struct {
	db  *gorm.DB
	cfg *config.Config
	sys *sysconf.Store // dynamic limits (hot-reloadable via the admin console)
}

// NewRiskService constructs the service.
func NewRiskService(db *gorm.DB, cfg *config.Config, sys *sysconf.Store) *RiskService {
	return &RiskService{db: db, cfg: cfg, sys: sys}
}

// CheckAddress performs the address risk check: returns the hit risk tag
// (BLACK blocks / FREEZE freeze alert / WATCH observation alert; empty = no risk)
func (s *RiskService) CheckAddress(chainID int64, addr string) (string, bool) {
	var row model.AddressBlacklist
	a := u.NormalizeAddress(addr)
	err := s.db.Where("chain_id = ? AND address = ?", chainID, a).First(&row).Error
	if err != nil {
		return "", false
	}
	tag := row.RiskTag
	if tag == "" {
		tag = model.RiskTagBlack // legacy data without a tag is treated as blacklist by default
	}
	return tag, true
}

// IsBlacklisted only the BLACK tag counts as a hard block.
func (s *RiskService) IsBlacklisted(chainID int64, addr string) bool {
	tag, hit := s.CheckAddress(chainID, addr)
	return hit && tag == model.RiskTagBlack
}

// AddBlacklist adds an address (idempotent upsert); riskTag: BLACK/FREEZE/WATCH
func (s *RiskService) AddBlacklist(chainID int64, addr, riskTag, remark string, operatorID int64) error {
	if !u.ValidAddress(addr) {
		return e.Newf(e.CodeParamError, "Invalid address format")
	}
	if riskTag == "" {
		riskTag = model.RiskTagBlack
	}
	switch riskTag {
	case model.RiskTagBlack, model.RiskTagFreeze, model.RiskTagWatch:
	default:
		return e.Newf(e.CodeParamError, "Invalid risk tag: %s (BLACK/FREEZE/WATCH)", riskTag)
	}
	row := model.AddressBlacklist{
		ChainID:    chainID,
		Address:    u.NormalizeAddress(addr),
		RiskTag:    riskTag,
		Remark:     remark,
		OperatorID: operatorID,
		CreateTime: time.Now(),
	}
	return s.db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "chain_id"}, {Name: "address"}},
		DoUpdates: clause.AssignmentColumns([]string{"risk_tag", "remark", "operator_id"}),
	}).Create(&row).Error
}

// ListBlacklist lists the address book with pagination.
func (s *RiskService) ListBlacklist(page, size int) (int64, []model.AddressBlacklist, error) {
	var total int64
	if err := s.db.Model(&model.AddressBlacklist{}).Count(&total).Error; err != nil {
		return 0, nil, err
	}
	var list []model.AddressBlacklist
	err := s.db.Order("id DESC").Offset((page - 1) * size).Limit(size).Find(&list).Error
	return total, list, err
}

// WithdrawLimitCheck validates withdrawal limits (single-transaction limit hot-reloadable via the admin console)
//   - single amount over limit → needManual=true (escalate to manual approval)
//   - daily cumulative over limit → reject
func (s *RiskService) WithdrawLimitCheck(accountID int64, asset string, amount decimal.Decimal) (needManual bool, reason string, err error) {
	single := s.sys.Decimal(sysconf.KeyWithdrawSingleLimit, decimal.RequireFromString(s.cfg.Risk.WithdrawSingleLimit))
	daily := s.sys.Decimal(sysconf.KeyWithdrawDailyLimit, decimal.RequireFromString(s.cfg.Risk.WithdrawDailyLimit))
	if amount.GreaterThan(single) {
		return true, "single amount over limit (large amount escalated to manual approval)", nil
	}
	var sum struct {
		Total *decimal.Decimal
	}
	dbErr := s.db.Table(model.WithdrawOrder{}.TableName()).
		Select("COALESCE(SUM(amount),0) AS total").
		Where("account_id = ? AND asset_symbol = ? AND order_status != ?",
			accountID, asset, model.WithdrawFailed).
		Where("create_time >= ?", time.Now().Truncate(24*time.Hour)).
		Scan(&sum).Error
	if dbErr != nil {
		return false, "", dbErr
	}
	today := decimal.Zero
	if sum.Total != nil {
		today = *sum.Total
	}
	if today.Add(amount).GreaterThan(daily) {
		return false, "", e.Newf(e.CodeRiskLimit, "Daily cumulative withdrawal limit exceeded: withdrawn=%s current=%s limit=%s",
			today.String(), amount.String(), daily.String())
	}
	return false, "", nil // reaching here means the single amount is within the limit
}
