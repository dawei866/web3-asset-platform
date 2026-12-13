// Integration tests for new middle-platform capabilities: address risk tags + backend dynamic config hot reload
// (corresponds to requirement doc §3.4.3 risk tags, §8.3 backend configurability)
package inttest

import (
	"strings"
	"testing"

	"web3-asset-platform/internal/model"
	bizerr "web3-asset-platform/internal/pkg/e"
	"web3-asset-platform/internal/pkg/sysconf"
	"web3-asset-platform/internal/testutil"
)

// ---- Capability 1: address risk tags ----

// TestCapability_RiskTag verifies tiered handling by risk tag:
//   - BLACK  → withdrawal application rejected outright
//   - FREEZE → forced manual risk review + RISK_ALERT warning work order
func TestCapability_RiskTag(t *testing.T) {
	e := testutil.New(t)

	freezeAddr := "0x" + strings.Repeat("dd", 20)
	// Add a FREEZE-tagged address
	if err := e.Risk.AddBlacklist(e.Cfg.Chain.ChainID, freezeAddr, model.RiskTagFreeze, "test freeze warning", 1); err != nil {
		t.Fatalf("failed to add FREEZE address: %v", err)
	}

	// FREEZE: not rejected, but forced manual review + warning work order
	order, err := e.Withdraw.Apply(e.User1ID, model.AssetUSDC, d(100), freezeAddr)
	if err != nil {
		t.Fatalf("FREEZE tag should not reject outright: %v", err)
	}
	if order.OrderStatus != model.WithdrawRiskAudit {
		t.Fatalf("FREEZE tag should force manual risk review, actual status=%s", order.OrderStatus)
	}
	if n := e.Count(t, &model.WorkOrder{}, "work_type = ?", model.WorkTypeRiskAlert); n != 1 {
		t.Fatalf("expected 1 RISK_ALERT warning work order, got %d", n)
	}
	// Risk rejection → unfreeze and roll back
	if err := e.Withdraw.RiskAudit(order.ID, 3, false, "rejected by risk tag"); err != nil {
		t.Fatalf("risk audit failed: %v", err)
	}
	total, frozen := e.Balance(t, e.User1ID, model.AssetUSDC)
	if !total.Equal(d(10000)) || !frozen.IsZero() {
		t.Fatalf("after rejection expected unfrozen 10000/0, actual %s/%s", total, frozen)
	}

	// BLACK: rejected outright (seed demo blacklist address)
	_, err = e.Withdraw.Apply(e.User1ID, model.AssetUSDC, d(100), "0x9999999999999999999999999999999999999999")
	if err == nil {
		t.Fatal("BLACK tag should reject outright")
	}
	bizErr, ok := err.(*bizerr.BizError)
	if !ok || bizErr.Code != bizerr.CodeRiskRejected {
		t.Fatalf("expected risk interception error, actual: %v", err)
	}

	// Untagged address: passes through normally to accountant review
	order2, err := e.Withdraw.Apply(e.User1ID, model.AssetUSDC, d(100), withdrawTarget)
	if err != nil {
		t.Fatalf("application with a normal address failed: %v", err)
	}
	if order2.OrderStatus != model.WithdrawAccountAudit {
		t.Fatalf("small normal withdrawal should pass through to accountant review, actual status=%s", order2.OrderStatus)
	}
}

// ---- Capability 2: backend dynamic config hot reload ----

// TestCapability_DynamicLimits verifies that changing the single-withdrawal limit takes effect immediately (no restart needed)
func TestCapability_DynamicLimits(t *testing.T) {
	e := testutil.New(t)

	// Default limit 10000: applying 3000 passes through to accountant review
	order, err := e.Withdraw.Apply(e.User1ID, model.AssetUSDC, d(3000), withdrawTarget)
	if err != nil {
		t.Fatalf("application failed under the default limit: %v", err)
	}
	if order.OrderStatus != model.WithdrawAccountAudit {
		t.Fatalf("3000 under the default limit should pass through to accountant review, actual=%s", order.OrderStatus)
	}
	_ = e.Withdraw.RiskAudit(order.ID, 3, false, "reclaim")
	_ = e.Withdraw.FundAudit(order.ID, 2, false, "reclaim")

	// Backend lowers the single-withdrawal limit to 2000: the same 3000 is routed to manual risk review
	if err := e.Sys.Set(sysconf.KeyWithdrawSingleLimit, "2000", "test lowering the limit"); err != nil {
		t.Fatalf("failed to write dynamic config: %v", err)
	}
	order2, err := e.Withdraw.Apply(e.User1ID, model.AssetUSDC, d(3000), withdrawTarget)
	if err != nil {
		t.Fatalf("application failed under the new limit: %v", err)
	}
	if order2.OrderStatus != model.WithdrawRiskAudit {
		t.Fatalf("amount over the dynamic limit should be routed to manual review, actual status=%s", order2.OrderStatus)
	}
	// Read-back verification
	if v := e.Sys.Get(sysconf.KeyWithdrawSingleLimit, ""); v != "2000" {
		t.Fatalf("dynamic config read-back mismatch: %s", v)
	}
}

// TestCapability_DynamicConfirmThreshold verifies that changing the block confirmation threshold takes effect immediately (new orders snapshot the new threshold)
func TestCapability_DynamicConfirmThreshold(t *testing.T) {
	e := testutil.New(t)

	// Backend changes the confirmation threshold from 3 to 2
	if err := e.Sys.Set(sysconf.KeyConfirmThreshold, "2", "test lowering the confirmation threshold"); err != nil {
		t.Fatalf("failed to write dynamic config: %v", err)
	}

	// Deposit 100: the new order snapshots the new threshold
	depositUSDC(t, e, "0xa111111111111111111111111111111111111111", 100)
	e.Sync(t)
	var ro model.RechargeOrder
	if err := e.DB.First(&ro, "target_account_id = ?", e.User1ID).Error; err != nil {
		t.Fatalf("failed to query the recharge order: %v", err)
	}
	if ro.ConfirmThreshold != 2 {
		t.Fatalf("new order should snapshot the dynamic threshold 2, actual %d", ro.ConfirmThreshold)
	}

	// Advance 1 empty block: confirmations=2 meets the dynamic threshold → credited (the old threshold 3 requires advancing 2 empty blocks)
	e.Mock.ForceAdvanceBlocks(1)
	e.Sync(t)
	if n := e.Count(t, &model.RechargeOrder{}, "order_status = ?", model.RechargeSuccess); n != 1 {
		t.Fatal("with the dynamic threshold, 2 confirmations should credit the deposit")
	}
	total, _ := e.Balance(t, e.User1ID, model.AssetUSDC)
	if !total.Equal(d(10100)) {
		t.Fatalf("after crediting expected 10100, actual %s", total)
	}
}
