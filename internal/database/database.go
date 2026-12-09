package database

import (
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"web3-asset-platform/internal/config"
)

// Open 初始化 Gorm 连接
func Open(cfg *config.Config) (*gorm.DB, error) {
	db, err := gorm.Open(postgres.New(postgres.Config{
		DSN:                  cfg.Database.DSN,
		PreferSimpleProtocol: true,
	}), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Warn),
	})
	if err != nil {
		return nil, fmt.Errorf("连接数据库失败: %w", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}
	sqlDB.SetMaxIdleConns(5)
	sqlDB.SetMaxOpenConns(50)
	sqlDB.SetConnMaxLifetime(time.Hour)
	return db, nil
}

// EnsureSchema 幂等执行 init.sql 建表
func EnsureSchema(db *gorm.DB, sqlFilePath string) error {
	raw, err := readFile(sqlFilePath)
	if err != nil {
		return fmt.Errorf("读取 init.sql 失败: %w", err)
	}
	statements := splitSQL(string(raw))
	for _, stmt := range statements {
		stmt = strings.TrimSpace(stmt)
		if stmt == "" {
			continue
		}
		if err := db.Exec(stmt).Error; err != nil {
			return fmt.Errorf("执行DDL失败: %w\nSQL: %.200s", err, stmt)
		}
	}
	log.Printf("[db] schema initialized (%d statements)", len(statements))
	return nil
}

// splitSQL SQL切分：按分号断句；支持 $$ dollar-quoting（函数体内分号不切断）与 -- 行注释
func splitSQL(sqlText string) []string {
	var out []string
	var cur strings.Builder
	inDollar := false
	i, n := 0, len(sqlText)
	for i < n {
		c := sqlText[i]
		// 行注释：跳到行尾（保留换行符）
		if !inDollar && c == '-' && i+1 < n && sqlText[i+1] == '-' {
			j := strings.IndexByte(sqlText[i:], '\n')
			if j == -1 {
				break
			}
			i += j
			continue
		}
		// dollar-quote 开关
		if c == '$' && i+1 < n && sqlText[i+1] == '$' {
			inDollar = !inDollar
			cur.WriteString("$$")
			i += 2
			continue
		}
		// 语句边界
		if c == ';' && !inDollar {
			stmt := strings.TrimSpace(cur.String())
			if stmt != "" {
				out = append(out, stmt)
			}
			cur.Reset()
			i++
			continue
		}
		cur.WriteByte(c)
		i++
	}
	if tail := strings.TrimSpace(cur.String()); tail != "" {
		out = append(out, tail)
	}
	return out
}

func readFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}
