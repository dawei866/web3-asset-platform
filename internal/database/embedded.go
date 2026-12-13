package database

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	embeddedpostgres "github.com/fergusstrange/embedded-postgres"

	"web3-asset-platform/internal/config"
)

// StartEmbedded launches an in-process PostgreSQL so the server can run without a local database install.
// Uses the V16 binary (PG18 crashes on Windows) + Locale=C (avoids initdb crashes under Chinese GBK locales);
// the binary archive download cache is shared with integration tests (~/.embedded-postgres-go/*.txz, instant startup once downloaded),
// but the extraction directory is separate (extracted-server): the library's Start() wipes and recreates the extraction directory,
// and sharing the default directory with integration tests causes cross-process DLL locking (tests cannot run while the server is up).
// Returns a stop function for graceful shutdown.
func StartEmbedded(cfg *config.Config) (func(), error) {
	dataPath := cfg.Database.EmbeddedDataPath
	if dataPath == "" {
		dataPath = "pgdata-server"
	}
	runtimePath := defaultRuntimePath("extracted-server")
	pg := embeddedpostgres.NewDatabase(
		embeddedpostgres.DefaultConfig().
			Version(embeddedpostgres.V16).
			Port(uint32(cfg.Database.EmbeddedPort)).
			Username("postgres").
			Password("postgres").
			Database("web3app").
			DataPath(dataPath).
			RuntimePath(runtimePath). // extraction directory bound to the server; tests use the default extracted
			Locale("C").
			Encoding("UTF8").
			StartTimeout(5*time.Minute), // first run includes the binary download
	)
	if err := pg.Start(); err != nil {
		return nil, fmt.Errorf("failed to start embedded PostgreSQL: %w", err)
	}
	return func() { _ = pg.Stop() }, nil
}

// defaultRuntimePath returns the extraction directory: placed under ~/.embedded-postgres-go/<name> by default,
// alongside the library default (shared download cache, isolated extraction).
func defaultRuntimePath(name string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return name
	}
	return filepath.Join(home, ".embedded-postgres-go", name)
}

// EmbeddedDSN returns the DSN for the embedded instance
func EmbeddedDSN(port int) string {
	return fmt.Sprintf("host=127.0.0.1 user=postgres password=postgres dbname=web3app port=%d sslmode=disable TimeZone=Asia/Shanghai", port)
}
