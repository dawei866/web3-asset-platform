// Package sysconf 动态配置：后台可配置热更新（区块确认阈值、风控限额等）。
// 配置优先级：t_sys_config(DB) > 默认值(yaml 解析后传入)；读取失败自动回退默认值，不阻塞业务。
package sysconf

import (
	"strconv"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"web3-asset-platform/internal/model"
)

// 配置键
const (
	KeyConfirmThreshold     = "confirm_threshold"      // 区块确认阈值（新订单快照）
	KeyFinalThreshold       = "final_threshold"        // 最终确认阈值（网关FINAL判定）
	KeyWithdrawSingleLimit  = "withdraw_single_limit"  // 单笔提现限额
	KeyWithdrawDailyLimit   = "withdraw_daily_limit"   // 单日累计提现限额
	KeyPendingTimeoutMinutes = "pending_timeout_minutes" // 网关pending超时(分钟)
)

// Store 动态配置存储
type Store struct {
	db  *gorm.DB
	def map[string]string // 默认值兜底
}

// New 构造：defaults 为 yaml 默认值（key→string）
func New(db *gorm.DB, defaults map[string]string) *Store {
	return &Store{db: db, def: defaults}
}

// Get 读配置：DB 值优先，无记录/异常回退默认值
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

// Int64 整型配置
func (s *Store) Int64(key string, def int64) int64 {
	v, err := strconv.ParseInt(s.Get(key, ""), 10, 64)
	if err != nil || v <= 0 {
		return def
	}
	return v
}

// Decimal 数值配置（金额/限额）
func (s *Store) Decimal(key string, def decimal.Decimal) decimal.Decimal {
	v, err := decimal.NewFromString(s.Get(key, ""))
	if err != nil || !v.IsPositive() {
		return def
	}
	return v
}

// Set 写配置（幂等 upsert）
func (s *Store) Set(key, value, remark string) error {
	row := model.SysConfig{ConfigKey: key, ConfigValue: value, Remark: remark}
	return s.db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "config_key"}},
		DoUpdates: clause.AssignmentColumns([]string{"config_value", "update_time"}),
	}).Create(&row).Error
}

// All 全量配置列表（管理后台展示）
func (s *Store) All() ([]model.SysConfig, error) {
	var list []model.SysConfig
	err := s.db.Order("config_key").Find(&list).Error
	return list, err
}
