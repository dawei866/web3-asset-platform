// Package inttest 集成测试入口：启动嵌入式 PostgreSQL 后运行全部用例
package inttest

import (
	"os"
	"testing"

	"web3-asset-platform/internal/testutil"
)

func TestMain(m *testing.M) {
	os.Exit(testutil.Run(m))
}
