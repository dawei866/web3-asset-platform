// Package model is the data model layer: GORM mappings for 18 tables + state machine constants.
// Fields correspond one-to-one with the DDL in scripts/init.sql; table names are explicitly mapped
// with the t_ prefix via TableName().
package model

import "time"

// ---- role constants ----
const (
	RoleAdmin      = "ADMIN"      // system administrator (full permissions)
	RoleOperator   = "OPERATOR"   // platform operations (business entry)
	RoleAccountant = "ACCOUNTANT" // fund accountant (review/reconciliation/work orders)
	RoleRisk       = "RISK"       // risk officer (auditing/blacklists)
)

// SysRole is the role table t_sys_role.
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

// SysUser is the admin user table t_sys_user.
type SysUser struct {
	ID           int64     `json:"id" gorm:"primaryKey"`
	Username     string    `json:"username"`
	PasswordHash string    `json:"-"` // hash never exposed
	RealName     string    `json:"real_name"`
	RoleCode     string    `json:"role_code"`
	Enable       bool      `json:"enable"`
	CreateTime   time.Time `gorm:"autoCreateTime" json:"create_time"`
	UpdateTime   time.Time `gorm:"autoUpdateTime" json:"update_time"`
	IsDeleted    bool      `json:"is_deleted"`
}

func (SysUser) TableName() string { return "t_sys_user" }

// Address risk tags: BLACK blocks outright; FREEZE raises a freeze alert (escalated to manual review); WATCH is an observation alert
const (
	RiskTagBlack  = "BLACK"
	RiskTagFreeze = "FREEZE"
	RiskTagWatch  = "WATCH"
)

// AddressBlacklist is the address blacklist/whitelist table t_address_blacklist (with risk tags).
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

// SysConfig is the system dynamic config table t_sys_config (hot-reloadable via the admin console).
type SysConfig struct {
	ID          int64     `json:"id" gorm:"primaryKey"`
	ConfigKey   string    `json:"config_key"`
	ConfigValue string    `json:"config_value"`
	Remark      string    `json:"remark"`
	UpdateTime  time.Time `gorm:"autoUpdateTime" json:"update_time"`
}

func (SysConfig) TableName() string { return "t_sys_config" }
