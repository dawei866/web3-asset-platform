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

// Open initializes the GORM connection
func Open(cfg *config.Config) (*gorm.DB, error) {
	db, err := gorm.Open(postgres.New(postgres.Config{
		DSN:                  cfg.Database.DSN,
		PreferSimpleProtocol: true,
	}), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Warn),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to connect to database: %w", err)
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

// EnsureSchema idempotently executes init.sql to create the schema
func EnsureSchema(db *gorm.DB, sqlFilePath string) error {
	raw, err := readFile(sqlFilePath)
	if err != nil {
		return fmt.Errorf("failed to read init.sql: %w", err)
	}
	statements := splitSQL(string(raw))
	for _, stmt := range statements {
		stmt = strings.TrimSpace(stmt)
		if stmt == "" {
			continue
		}
		if err := db.Exec(stmt).Error; err != nil {
			return fmt.Errorf("failed to execute DDL: %w\nSQL: %.200s", err, stmt)
		}
	}
	log.Printf("[db] schema initialized (%d statements)", len(statements))
	return nil
}

// splitSQL splits SQL into statements by semicolons; supports $$ dollar-quoting (semicolons inside function bodies are kept) and -- line comments
func splitSQL(sqlText string) []string {
	var out []string
	var cur strings.Builder
	inDollar := false
	i, n := 0, len(sqlText)
	for i < n {
		c := sqlText[i]
		// line comment: skip to end of line (keep the newline)
		if !inDollar && c == '-' && i+1 < n && sqlText[i+1] == '-' {
			j := strings.IndexByte(sqlText[i:], '\n')
			if j == -1 {
				break
			}
			i += j
			continue
		}
		// dollar-quote toggle
		if c == '$' && i+1 < n && sqlText[i+1] == '$' {
			inDollar = !inDollar
			cur.WriteString("$$")
			i += 2
			continue
		}
		// statement boundary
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
