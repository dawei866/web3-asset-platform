package database

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	embeddedpostgres "github.com/fergusstrange/embedded-postgres"

	"web3-asset-platform/internal/config"
)

// StartEmbedded 启动进程内 PostgreSQL（本机无需安装数据库即可运行 server）。
// 使用 V16 二进制（PG18 Windows 崩溃）+ Locale=C（中文 GBK 区域 initdb 崩溃规避）；
// 二进制压缩包下载缓存与集成测试共享（~/.embedded-postgres-go/*.txz，已下载则秒级启动），
// 但解压目录独立（extracted-server）：库 Start() 会清空重建解压目录，
// 与集成测试共用默认目录时会因进程占用 DLL 互锁（服务端运行中跑不了测试）。
// 返回 stop 函数供优雅退出调用。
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
			RuntimePath(runtimePath). // 解压目录与服务端绑定，测试用默认 extracted
			Locale("C").
			Encoding("UTF8").
			StartTimeout(5*time.Minute), // 首次运行含二进制下载
	)
	if err := pg.Start(); err != nil {
		return nil, fmt.Errorf("启动嵌入式 PostgreSQL 失败: %w", err)
	}
	return func() { _ = pg.Stop() }, nil
}

// defaultRuntimePath 解压目录：默认放在 ~/.embedded-postgres-go/<name>，
// 与库默认目录并列（下载缓存共享、解压隔离）。
func defaultRuntimePath(name string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return name
	}
	return filepath.Join(home, ".embedded-postgres-go", name)
}

// EmbeddedDSN 嵌入式实例的连接串
func EmbeddedDSN(port int) string {
	return fmt.Sprintf("host=127.0.0.1 user=postgres password=postgres dbname=web3app port=%d sslmode=disable TimeZone=Asia/Shanghai", port)
}
