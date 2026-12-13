package u

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// GenOrderNo generates a business order number: prefix + yyyyMMddHHmmss + 8 random hex chars.
// Example: WD202610031530451a2b3c4d5
func GenOrderNo(prefix string) string {
	ts := time.Now().Format("20060102150405")
	randSuffix := make([]byte, 4)
	_, _ = rand.Read(randSuffix)
	return fmt.Sprintf("%s%s%s", prefix, ts, hex.EncodeToString(randSuffix))
}

// Order number prefix conventions
const (
	PrefixRecharge  = "RCH" // deposit order (generated from chain events)
	PrefixWithdraw  = "WD"  // withdrawal order
	PrefixRwaAsset  = "RWA" // RWA asset registration order
	PrefixRwaIssue  = "ISS" // RWA certificate issuance order
	PrefixRwaRedeem = "RED" // redemption/payout request
	PrefixSettle    = "STL" // stablecoin settlement order
	PrefixCheck     = "CHK" // reconciliation record
	PrefixWorkOrder = "WKO" // work order
	PrefixFlowNo    = "FLW" // fund flow number
)

// GenFlowNo generates a globally unique flow number: prefix + millisecond timestamp + 8 random hex chars (safe under high concurrency).
func GenFlowNo() string {
	ts := strings.Replace(time.Now().Format("20060102150405.000"), ".", "", 1)
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return fmt.Sprintf("FLW%s%s", ts, hex.EncodeToString(b))
}

// NormalizeAddress lowercases a chain address for canonical storage.
func NormalizeAddress(addr string) string { return strings.ToLower(strings.TrimSpace(addr)) }

// ValidAddress performs a simple EVM address format check (0x + 40 hex chars).
func ValidAddress(addr string) bool {
	addr = strings.TrimSpace(addr)
	if len(addr) != 42 || !strings.HasPrefix(addr, "0x") {
		return false
	}
	_, err := hex.DecodeString(addr[2:])
	return err == nil
}
