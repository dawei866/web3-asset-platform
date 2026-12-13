// Six core integration test cases, aligned with Part 3 "Test Points" of the Interface & Table Design doc:
//  1. Chain rollback scenario: reversal entry + work order + balance rollback
//  2. Event idempotency: re-pushing the same tx_hash+log_index must not double-book
//  3. Concurrent withdrawals: multiple concurrent withdrawals on one account; the freeze mechanism prevents over-withdrawal
//  4. Reconciliation anomaly: chain-ledger mismatch auto-creates a work order; automatic adjustment is forbidden
//  5. Fund flow validation: every operation produces a flow; pre/post balances chain up; history is immutable
//  6. Transaction pending timeout: status change + alert work order + manual cancel with unfreeze
package inttest

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"

	"web3-asset-platform/internal/model"
	"web3-asset-platform/internal/testutil"
)

// withdrawTarget is the withdrawal target address (not blacklisted; 0x + 40 hex chars, built with Repeat to avoid miscounting digits)
var withdrawTarget = "0x" + strings.Repeat("cc", 20)

func d(v int64) decimal.Decimal { return decimal.NewFromInt(v) }

// depositUSDC simulates a user deposit (user address → platform hot wallet) and returns the tx hash
func depositUSDC(t *testing.T, e *testutil.Env, from string, amount int64) string {
	t.Helper()
	txHash, err := e.Mock.SimulateDeposit(from, e.Cfg.Chain.HotWalletAddress, e.Cfg.Chain.Contracts.USDC, e.RawUSDC(amount))
	if err != nil {
		t.Fatalf("failed to simulate deposit: %v", err)
	}
	return txHash
}

// applyAndAudit applies for a withdrawal, passes accountant review and broadcasts (small-amount fast path)
func applyAndAudit(t *testing.T, e *testutil.Env, accountID int64, amount decimal.Decimal) *model.WithdrawOrder {
	t.Helper()
	order, err := e.Withdraw.Apply(accountID, model.AssetUSDC, amount, withdrawTarget)
	if err != nil {
		t.Fatalf("withdrawal application failed: %v", err)
	}
	if err := e.Withdraw.FundAudit(order.ID, 2, true, "test approve"); err != nil {
		t.Fatalf("accountant review failed: %v", err)
	}
	return order
}

// ---- Test point 1: chain rollback reversal ----

func TestPoint1_ChainRollbackRedReverse(t *testing.T) {
	e := testutil.New(t)

	// Deposit 500 USDC and credit it (packed in block 2; advance 2 empty blocks so confirmations reach 3)
	txHash := depositUSDC(t, e, "0xa111111111111111111111111111111111111111", 500)
	e.Mock.ForceAdvanceBlocks(2)
	e.Sync(t)

	total, frozen := e.Balance(t, e.User1ID, model.AssetUSDC)
	if !total.Equal(d(10500)) || !frozen.IsZero() {
		t.Fatalf("after deposit crediting expected 10500/0, actual %s/%s", total, frozen)
	}
	if n := e.Count(t, &model.RechargeOrder{}, "order_status = ?", model.RechargeSuccess); n != 1 {
		t.Fatalf("expected 1 successful recharge order, got %d", n)
	}

	// Trigger a chain fork rollback: drop blocks 2-4 (including the deposit tx) and re-mine empty blocks at the same heights
	e.Mock.RequestReorg(3)
	e.Sync(t)

	// Check 1: balance rolled back
	total, frozen = e.Balance(t, e.User1ID, model.AssetUSDC)
	if !total.Equal(d(10000)) || !frozen.IsZero() {
		t.Fatalf("after rollback expected balance restored to 10000/0, actual %s/%s", total, frozen)
	}
	// Check 2: order set to ROLLBACK
	if n := e.Count(t, &model.RechargeOrder{}, "order_status = ?", model.RechargeRollback); n != 1 {
		t.Fatalf("expected 1 ROLLBACK recharge order, got %d", n)
	}
	// Check 3: a RED_ROLLBACK reversal flow is created (amount -500, post balance back to 10000)
	var redFlow model.FundFlow
	if err := e.DB.Where("account_id = ? AND flow_type = ?", e.User1ID, model.FlowTypeRedRollback).
		First(&redFlow).Error; err != nil {
		t.Fatalf("reversal flow not found: %v", err)
	}
	if !redFlow.Amount.Equal(d(-500)) {
		t.Fatalf("reversal amount expected -500, actual %s", redFlow.Amount)
	}
	if !redFlow.PostBalance.Equal(d(10000)) {
		t.Fatalf("post balance after reversal expected 10000, actual %s", redFlow.PostBalance)
	}
	if !strings.Contains(redFlow.Remark, txHash) && redFlow.TxHash != txHash {
		// The reversal flow should reference the original tx hash
		t.Fatalf("reversal flow does not reference the original tx hash: remark=%s tx=%s", redFlow.Remark, redFlow.TxHash)
	}
	// Check 4: block rollback work orders created (1 per-order + 1 summary)
	if n := e.Count(t, &model.WorkOrder{}, "work_type = ?", model.WorkTypeBlockRollback); n != 2 {
		t.Fatalf("expected 2 BLOCK_ROLLBACK work orders (per-order + summary), got %d", n)
	}
	// Check 5: chain event set to ROLLBACK
	if n := e.Count(t, &model.ChainEventRaw{}, "status = ?", model.EventStatusRollback); n != 1 {
		t.Fatalf("expected 1 ROLLBACK event, got %d", n)
	}
	// Check 6: sync cursor — on rollback it is first reset to the pre-rollback position (1), then after this sync round it catches up to the latest height (4)
	var sp model.ChainSyncPoint
	if err := e.DB.Where("contract_address = ?", e.Cfg.Chain.Contracts.USDC).First(&sp).Error; err != nil {
		t.Fatalf("failed to query the sync cursor: %v", err)
	}
	if sp.LastSyncedBlock != 4 {
		t.Fatalf("after resync following rollback, the cursor should catch up to the latest height 4, actual %d", sp.LastSyncedBlock)
	}
	// Catch-up must not re-consume the rolled-back event (still only 1 event, no double crediting)
	if n := e.Count(t, &model.ChainEventRaw{}, "tx_hash = ?", txHash); n != 1 {
		t.Fatalf("expected still 1 event after resync, got %d", n)
	}
	// Check 7: a reversal flow cannot be reversed again (financial rule)
	err := e.DB.Transaction(func(tx *gorm.DB) error {
		return e.Ledger.Reverse(tx, &redFlow, "TEST", redFlow.ID, "duplicate reversal")
	})
	if err == nil || !strings.Contains(err.Error(), "cannot be reversed again") {
		t.Fatalf("reversing a reversal flow should be rejected, actual err=%v", err)
	}
}

// ---- Test point 2: event idempotency ----

func TestPoint2_EventIdempotent(t *testing.T) {
	e := testutil.New(t)

	txHash := depositUSDC(t, e, "0xa111111111111111111111111111111111111111", 500)
	e.Mock.ForceAdvanceBlocks(2)
	e.Sync(t)

	if baseTotal, _ := e.Balance(t, e.User1ID, model.AssetUSDC); !baseTotal.Equal(d(10500)) {
		t.Fatal("precondition failed: deposit not credited")
	}

	// Scenario A: simulate RPC re-push — reset the sync cursor and re-sync the same block range
	if err := e.DB.Model(&model.ChainSyncPoint{}).
		Where("contract_address = ?", e.Cfg.Chain.Contracts.USDC).
		Update("last_synced_block", 1).Error; err != nil {
		t.Fatalf("failed to reset the sync cursor: %v", err)
	}
	e.Sync(t)

	// Scenario B: business-layer duplicate push of the same event (call again with the same txHash+logIndex)
	var order model.RechargeOrder
	if err := e.DB.First(&order, "tx_hash = ?", txHash).Error; err != nil {
		t.Fatalf("failed to query the recharge order: %v", err)
	}
	var ev model.ChainEventRaw
	if err := e.DB.First(&ev, "tx_hash = ?", txHash).Error; err != nil {
		t.Fatalf("failed to query the chain event: %v", err)
	}
	if err := e.Recharge.OnDepositEvent(order.TxHash, uint64(order.LogIndex), ev.BlockNumber,
		ev.BlockHash, order.FromAddress, e.Cfg.Chain.HotWalletAddress, order.Amount); err != nil {
		t.Fatalf("duplicate push should not error: %v", err)
	}

	// Verify: order/event/crediting flow each exactly 1 record, balance unchanged
	if n := e.Count(t, &model.RechargeOrder{}, "tx_hash = ?", txHash); n != 1 {
		t.Fatalf("expected 1 recharge order after duplicate push, got %d", n)
	}
	if n := e.Count(t, &model.ChainEventRaw{}, "tx_hash = ?", txHash); n != 1 {
		t.Fatalf("expected 1 chain event after duplicate push, got %d", n)
	}
	if n := e.Count(t, &model.FundFlow{}, "biz_type = ? AND flow_type = ?", "RECHARGE_ORDER", model.FlowTypeRecharge); n != 1 {
		t.Fatalf("expected 1 crediting flow after duplicate push, got %d", n)
	}
	if dupTotal, _ := e.Balance(t, e.User1ID, model.AssetUSDC); !dupTotal.Equal(d(10500)) {
		t.Fatalf("duplicate push caused double booking: balance %s", dupTotal)
	}
}

// ---- Test point 3: concurrent withdrawals ----

func TestPoint3_ConcurrentWithdrawNoOverspend(t *testing.T) {
	e := testutil.New(t)

	// User 2 has 5000; 20 concurrent withdrawals of 500 each → expect exactly 10 successes and 10 rejections for insufficient balance
	const n = 20
	var wg sync.WaitGroup
	var mu sync.Mutex
	var okCnt, failCnt int
	var firstErr string

	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := e.Withdraw.Apply(e.User2ID, model.AssetUSDC, d(500), withdrawTarget)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				okCnt++
				return
			}
			failCnt++
			if firstErr == "" {
				firstErr = err.Error()
			}
		}()
	}
	wg.Wait()

	if okCnt != 10 || failCnt != 10 {
		t.Fatalf("concurrent withdrawals expected 10 success/10 rejected, actual %d/%d", okCnt, failCnt)
	}
	if !strings.Contains(firstErr, "Insufficient available balance") {
		t.Fatalf("rejection reason should be insufficient balance, actual: %s", firstErr)
	}
	// Freezes exactly exhaust the whole balance and never over-withdraw
	total, frozen := e.Balance(t, e.User2ID, model.AssetUSDC)
	if !total.Equal(d(5000)) || !frozen.Equal(d(5000)) {
		t.Fatalf("after concurrency expected total=5000 frozen=5000, actual %s/%s", total, frozen)
	}
	// Successful orders are all pending accountant review (small-amount fast path); failed transactions roll back and leave no order
	if n := e.Count(t, &model.WithdrawOrder{}, "order_status = ?", model.WithdrawAccountAudit); n != 10 {
		t.Fatalf("expected 10 withdrawal orders pending review, got %d", n)
	}
	if n := e.Count(t, &model.WithdrawOrder{}, "1=1"); n != 10 {
		t.Fatalf("failed applications should roll back and leave no order, actual order count %d", n)
	}
	// Each successful freeze produces 1 FREEZE flow
	if n := e.Count(t, &model.FundFlow{}, "account_id = ? AND flow_type = ?", e.User2ID, model.FlowTypeFreeze); n != 10 {
		t.Fatalf("expected 10 freeze flows, got %d", n)
	}
}

// ---- Test point 4: reconciliation anomaly ----

func TestPoint4_ReconciliationMismatchWorkOrder(t *testing.T) {
	e := testutil.New(t)

	// Baseline: all three dimensions are balanced with no discrepancy work orders
	for _, ct := range []string{model.CheckTypeCexWallet, model.CheckTypeRwa, model.CheckTypeStableSpecial} {
		rec, err := e.Check.Run(context.Background(), ct)
		if err != nil {
			t.Fatalf("baseline reconciliation %s failed: %v", ct, err)
		}
		if rec.CheckResult != model.CheckResultEqual {
			t.Fatalf("baseline reconciliation %s expected EQUAL, actual %s (chain=%s ledger=%s)", ct, rec.CheckResult, rec.ChainBalance, rec.LedgerBalance)
		}
	}
	if n := e.Count(t, &model.WorkOrder{}, "work_type = ?", model.WorkTypeFundDiff); n != 0 {
		t.Fatalf("baseline should have no discrepancy work orders, got %d", n)
	}

	// Create a chain-ledger mismatch: directly tamper with the ledger balance (simulate the ledger under-recording 1000)
	if err := e.DB.Exec(`UPDATE t_account_balance SET total_balance = total_balance - 1000
		WHERE account_id = ? AND asset_symbol = ?`, e.User1ID, model.AssetUSDC).Error; err != nil {
		t.Fatalf("failed to create the mismatch: %v", err)
	}

	rec, err := e.Check.Run(context.Background(), model.CheckTypeCexWallet)
	if err != nil {
		t.Fatalf("reconciliation failed: %v", err)
	}
	// Check 1: result is AMOUNT_NOT_MATCH with both balances recorded
	if rec.CheckResult != model.CheckResultAmountNotMatch {
		t.Fatalf("expected AMOUNT_NOT_MATCH, actual %s", rec.CheckResult)
	}
	if !rec.ChainBalance.Equal(d(15000)) || !rec.LedgerBalance.Equal(d(14000)) {
		t.Fatalf("reconciliation snapshot expected chain=15000 ledger=14000, actual chain=%s ledger=%s", rec.ChainBalance, rec.LedgerBalance)
	}
	// Check 2: a fund discrepancy work order is created automatically
	if n := e.Count(t, &model.WorkOrder{}, "work_type = ? AND biz_type = ?", model.WorkTypeFundDiff, "CHECK_RECORD"); n != 1 {
		t.Fatalf("expected 1 reconciliation discrepancy work order, got %d", n)
	}
	// Check 3: automatic adjustment forbidden — balance keeps the tampered value and no new fund flows are added
	total, _ := e.Balance(t, e.User1ID, model.AssetUSDC)
	if !total.Equal(d(9000)) {
		t.Fatalf("balance was changed by the system after reconciliation (automatic adjustment forbidden): %s", total)
	}
	if n := e.Count(t, &model.FundFlow{}, "account_id = ?", e.User1ID); n != 1 {
		t.Fatalf("reconciliation should produce no flows (only 1 SEED), got %d", n)
	}
}

// ---- Test point 5: fund flow integrity ----

func TestPoint5_FundFlowIntegrity(t *testing.T) {
	e := testutil.New(t)

	// Full path: deposit 500 credited → withdraw 300 broadcast on-chain and confirmed
	depositUSDC(t, e, "0xa111111111111111111111111111111111111111", 500)
	e.Mock.ForceAdvanceBlocks(2)
	e.Sync(t)

	order := applyAndAudit(t, e, e.User1ID, d(300))
	e.Mock.ForceAdvanceBlocks(2)
	e.Sync(t)

	// Withdrawal reaches terminal success
	var wo model.WithdrawOrder
	if err := e.DB.First(&wo, "id = ?", order.ID).Error; err != nil {
		t.Fatal(err)
	}
	if wo.OrderStatus != model.WithdrawSuccess {
		t.Fatalf("withdrawal order expected SUCCESS, actual %s (fail=%s)", wo.OrderStatus, wo.FailReason)
	}
	total, frozen := e.Balance(t, e.User1ID, model.AssetUSDC)
	if !total.Equal(d(10200)) || !frozen.IsZero() {
		t.Fatalf("after withdrawal expected 10200/0, actual %s/%s", total, frozen)
	}

	// Check 1: every fund operation has a flow (SEED crediting/deposit/freeze/withdrawal debit = 4)
	flows := e.Flows(t, e.User1ID, model.AssetUSDC)
	if len(flows) != 4 {
		t.Fatalf("expected 4 flows (SEED/deposit/freeze/withdrawal), got %d", len(flows))
	}
	wantTypes := []string{model.FlowTypeRecharge, model.FlowTypeRecharge, model.FlowTypeFreeze, model.FlowTypeWithdraw}
	for i, f := range flows {
		if f.FlowType != wantTypes[i] {
			t.Fatalf("flow #%d type expected %s, actual %s", i+1, wantTypes[i], f.FlowType)
		}
	}
	// Check 2: pre/post chains up + post = pre + amount (freeze-type flows keep post = pre)
	seen := map[string]bool{}
	for i, f := range flows {
		if seen[f.FlowNo] {
			t.Fatalf("duplicate flow number: %s", f.FlowNo)
		}
		seen[f.FlowNo] = true
		if i == 0 {
			if !f.PreBalance.IsZero() {
				t.Fatalf("first flow pre balance expected 0, actual %s", f.PreBalance)
			}
		} else if !f.PreBalance.Equal(flows[i-1].PostBalance) {
			t.Fatalf("flow chain broken: flow #%d pre=%s does not match previous post=%s", i+1, f.PreBalance, flows[i-1].PostBalance)
		}
		switch f.FlowType {
		case model.FlowTypeFreeze, model.FlowTypeUnfreeze:
			if !f.PostBalance.Equal(f.PreBalance) {
				t.Fatalf("freeze-type flow post should equal pre: %s -> %s", f.PreBalance, f.PostBalance)
			}
		default:
			if !f.PostBalance.Equal(f.PreBalance.Add(f.Amount)) {
				t.Fatalf("balance-type flow post != pre + amount: pre=%s amount=%s post=%s", f.PreBalance, f.Amount, f.PostBalance)
			}
		}
	}
	// Check 3: the last flow's post balance == current total balance (replay matches the ledger)
	if !flows[len(flows)-1].PostBalance.Equal(total) {
		t.Fatalf("flow replay balance %s does not match ledger balance %s", flows[len(flows)-1].PostBalance, total)
	}
	// Check 4: on-chain withdrawal event amount verified, no discrepancy work orders
	if n := e.Count(t, &model.WorkOrder{}, "work_type = ?", model.WorkTypeFundDiff); n != 0 {
		t.Fatalf("on-chain event matches the order, there should be no discrepancy work orders, got %d", n)
	}
	// Check 5: historical flows cannot be modified at the DB level (trigger as a safety net)
	err := e.DB.Exec(`UPDATE t_fund_flow SET amount = 999 WHERE id = ?`, flows[0].ID).Error
	if err == nil || !strings.Contains(err.Error(), "insert-only") {
		t.Fatalf("historical flow UPDATE should be blocked by the trigger, actual err=%v", err)
	}
}

// ---- Test point 6: transaction pending timeout ----

func TestPoint6_PendingTimeoutFrozenAndCancel(t *testing.T) {
	e := testutil.New(t)

	// Withdraw 500 and broadcast (no status advancement, simulating a long pending state)
	order := applyAndAudit(t, e, e.User2ID, d(500))
	var btx model.ChainBroadcastTx
	if err := e.DB.First(&btx, "biz_id = ? AND biz_type = ?", order.ID, model.BizTypeWithdraw).Error; err != nil {
		t.Fatalf("failed to query the broadcast transaction: %v", err)
	}
	if btx.TxStatus != model.TxStatusBroadcasted || btx.TxHash == "" {
		t.Fatalf("broadcast record expected BROADCASTED with a tx hash, actual status=%s tx=%s", btx.TxStatus, btx.TxHash)
	}
	total, frozen := e.Balance(t, e.User2ID, model.AssetUSDC)
	if !total.Equal(d(5000)) || !frozen.Equal(d(500)) {
		t.Fatalf("after broadcast expected total=5000 frozen=500, actual %s/%s", total, frozen)
	}

	// Trigger the pending timeout scan (negative timeout threshold → immediate hit)
	if err := e.GW.ScanTimeout(-1 * time.Second); err != nil {
		t.Fatalf("timeout scan failed: %v", err)
	}

	// Check 1: broadcast record and business order both transition to PENDING_TIMEOUT
	if err := e.DB.First(&btx, btx.ID).Error; err != nil {
		t.Fatal(err)
	}
	if btx.TxStatus != model.TxStatusPendingTimeout {
		t.Fatalf("broadcast record expected PENDING_TIMEOUT, actual %s", btx.TxStatus)
	}
	var wo2 model.WithdrawOrder
	if err := e.DB.First(&wo2, order.ID).Error; err != nil {
		t.Fatal(err)
	}
	if wo2.OrderStatus != model.WithdrawPendingTimeout {
		t.Fatalf("withdrawal order expected PENDING_TIMEOUT, actual %s", wo2.OrderStatus)
	}
	// Check 2: the alert work order has been created
	if n := e.Count(t, &model.WorkOrder{}, "work_type = ? AND biz_id = ?", model.WorkTypeWithdrawFail, order.ID); n != 1 {
		t.Fatalf("expected 1 timeout alert work order, got %d", n)
	}
	// Check 3: funds stay frozen before the manual decision
	_, frozen = e.Balance(t, e.User2ID, model.AssetUSDC)
	if !frozen.Equal(d(500)) {
		t.Fatalf("after timeout funds should stay frozen at 500, actual %s", frozen)
	}

	// Manual cancel: unfreeze + mark the order failed
	if err := e.Withdraw.Cancel(order.ID, 3); err != nil {
		t.Fatalf("manual cancel failed: %v", err)
	}
	total, frozen = e.Balance(t, e.User2ID, model.AssetUSDC)
	if !total.Equal(d(5000)) || !frozen.IsZero() {
		t.Fatalf("after cancel expected total=5000 frozen=0, actual %s/%s", total, frozen)
	}
	if n := e.Count(t, &model.WithdrawOrder{}, "id = ? AND order_status = ?", order.ID, model.WithdrawFailed); n != 1 {
		t.Fatalf("order expected FAILED after cancel, got %d", n)
	}
	// Cancel produces an UNFREEZE flow
	if n := e.Count(t, &model.FundFlow{}, "account_id = ? AND flow_type = ?", e.User2ID, model.FlowTypeUnfreeze); n != 1 {
		t.Fatalf("expected 1 unfreeze flow, got %d", n)
	}
}
