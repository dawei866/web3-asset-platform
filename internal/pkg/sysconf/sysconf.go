// Package sysconf provides dynamic configuration: hot-reloadable settings managed from the admin console
// (block confirmation thresholds, risk limits, etc.).
// Priority: t_sys_config (DB) > default values (parsed from yaml); on read failure it falls back to
// defaults automatically without blocking business logic.
package sysconf

import (
	"strconv"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"web3-asset-platform/internal/model"
)

// Configuration keys
const (
	KeyConfirmThreshold      = "confirm_threshold"       // block confirmation threshold (snapshot for new orders)
	KeyFinalThreshold        = "final_threshold"         // final confirmation threshold (gateway FINAL determination)
	KeyWithdrawSingleLimit   = "withdraw_single_limit"   // single withdrawal limit
	KeyWithdrawDailyLimit    = "withdraw_daily_limit"    // daily cumulative withdrawal limit
	KeyPendingTimeoutMinutes = "pending_timeout_minutes" // gateway pending timeout (minutes)
)

// Store is the dynamic configuration store.
type Store struct {
	db  *gorm.DB
	def map[string]string // default value fallback
}

// New constructs a store; defaults are the yaml defaults (key→string).
func New(db *gorm.DB, defaults map[string]string) *Store {
	return &Store{db: db, def: defaults}
}

// Get reads a config value: the DB value takes priority; falls back to defaults when the record is missing or read fails.
func (s *Store) Get(key, def string) string {
	var row model.SysConfig
	if err := s.db.Where("config_key = ?", key).First(&row).Error; err == nil && row.ConfigValue != "" {
		return row.ConfigValue
	}
	if v, ok := s.def[key]; ok && v != "" {
		return v
	}
	return def
}

// Int64 reads an integer config value.
func (s *Store) Int64(key string, def int64) int64 {
	v, err := strconv.ParseInt(s.Get(key, ""), 10, 64)
	if err != nil || v <= 0 {
		return def
	}
	return v
}

// Decimal reads a numeric config value (amounts/limits).
func (s *Store) Decimal(key string, def decimal.Decimal) decimal.Decimal {
	v, err := decimal.NewFromString(s.Get(key, ""))
	if err != nil || !v.IsPositive() {
		return def
	}
	return v
}

// Set writes a config value (idempotent upsert).
func (s *Store) Set(key, value, remark string) error {
	row := model.SysConfig{ConfigKey: key, ConfigValue: value, Remark: remark}
	return s.db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "config_key"}},
		DoUpdates: clause.AssignmentColumns([]string{"config_value", "update_time"}),
	}).Create(&row).Error
}

// All returns the full config list (displayed in the admin console).
func (s *Store) All() ([]model.SysConfig, error) {
	var list []model.SysConfig
	err := s.db.Order("config_key").Find(&list).Error
	return list, err
}
