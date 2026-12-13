// Package inttest is the integration test entry point: it starts an embedded PostgreSQL and runs all test cases
package inttest

import (
	"os"
	"testing"

	"web3-asset-platform/internal/testutil"
)

func TestMain(m *testing.M) {
	os.Exit(testutil.Run(m))
}
