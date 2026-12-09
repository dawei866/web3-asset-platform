// Package model 数据模型层：18张表的 Gorm 映射 + 状态机常量。
// 字段与 scripts/init.sql 的 DDL 一一对应；表名通过 TableName() 显式映射 t_ 前缀。
package model

import "time"

// ---- 角色常量 ----
const (
	RoleAdmin      = "ADMIN"      // 系统管理员（全量权限）
	RoleOperator   = "OPERATOR"   // 平台运营（业务录入）
	RoleAccountant = "ACCOUNTANT" // 资金会计（复核/对账/工单）
	RoleRisk       = "RISK"       // 风控专员（审核/黑名单）
)

// SysRole 角色表 t_sys_role
type SysRole struct {
	ID          int64     `json:"id" gorm:"primaryKey"`
	RoleCode    string    `json:"role_code"`
	RoleName    string    `json:"role_name"`
	Description string    `json:"description"`
	CreateTime  time.Time `gorm:"autoCreateTime" json:"create_time"`
	UpdateTime  time.Time `gorm:"autoUpdateTime" json:"update_time"`
	IsDeleted   bool      `json:"is_deleted"`
}

func (SysRole) TableName() string { return "t_sys_role" }

// SysUser 后台用户表 t_sys_user
type SysUser struct {
	ID           int64     `json:"id" gorm:"primaryKey"`
	Username     string    `json:"username"`
	PasswordHash string    `json:"-"` // 哈希不外泄
	RealName     string    `json:"real_name"`
	RoleCode     string    `json:"role_code"`
	Enable       bool      `json:"enable"`
	CreateTime   time.Time `gorm:"autoCreateTime" json:"create_time"`
	UpdateTime   time.Time `gorm:"autoUpdateTime" json:"update_time"`
	IsDeleted    bool      `json:"is_deleted"`
}

func (SysUser) TableName() string { return "t_sys_user" }

// 地址风险标签：BLACK 直接拦截；FREEZE 冻结预警（转人工审核）；WATCH 观察预警
const (
	RiskTagBlack  = "BLACK"
	RiskTagFreeze = "FREEZE"
	RiskTagWatch  = "WATCH"
)

// AddressBlacklist 地址黑白名单表 t_address_blacklist（含风险标签）
type AddressBlacklist struct {
	ID         int64     `json:"id" gorm:"primaryKey"`
	ChainID    int64     `json:"chain_id"`
	Address    string    `json:"address"`
	RiskTag    string    `json:"risk_tag"` // BLACK/FREEZE/WATCH
	Remark     string    `json:"remark"`
	OperatorID int64     `json:"operator_id"`
	CreateTime time.Time `gorm:"autoCreateTime" json:"create_time"`
}

func (AddressBlacklist) TableName() string { return "t_address_blacklist" }

// SysConfig 系统动态配置表 t_sys_config（后台可配置热更新）
type SysConfig struct {
	ID          int64     `json:"id" gorm:"primaryKey"`
	ConfigKey   string    `json:"config_key"`
	ConfigValue string    `json:"config_value"`
	Remark      string    `json:"remark"`
	UpdateTime  time.Time `gorm:"autoUpdateTime" json:"update_time"`
}

func (SysConfig) TableName() string { return "t_sys_config" }
