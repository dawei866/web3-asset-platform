// 六大集成测试用例：对齐《接口与表设计》第三部分「测试要点」
//  1. 链回滚场景：冲红流水 + 工单 + 余额回退
//  2. 事件幂等：重复推送同一 tx_hash+log_index 不重复记账
//  3. 提现并发：同账户并发多笔提现，冻结机制保证不超提
//  4. 对账异常：链-台账不一致自动生成工单，禁止自动调账
//  5. 资金流水校验：每笔操作必有流水，pre/post 链式连续，历史不可修改
//  6. 交易 pending 超时：状态变更 + 告警工单 + 人工撤销解冻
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

// withdrawTarget 提现目标地址（非黑名单；0x + 40位hex，用Repeat避免手数位数出错）
var withdrawTarget = "0x" + strings.Repeat("cc", 20)

func d(v int64) decimal.Decimal { return decimal.NewFromInt(v) }

// depositUSDC 模拟用户充值（用户地址 → 平台热钱包），返回交易哈希
func depositUSDC(t *testing.T, e *testutil.Env, from string, amount int64) string {
	t.Helper()
	txHash, err := e.Mock.SimulateDeposit(from, e.Cfg.Chain.HotWalletAddress, e.Cfg.Chain.Contracts.USDC, e.RawUSDC(amount))
	if err != nil {
		t.Fatalf("模拟充值失败: %v", err)
	}
	return txHash
}

// applyAndAudit 提现申请 + 会计复核通过并广播（小额直通路径）
func applyAndAudit(t *testing.T, e *testutil.Env, accountID int64, amount decimal.Decimal) *model.WithdrawOrder {
	t.Helper()
	order, err := e.Withdraw.Apply(accountID, model.AssetUSDC, amount, withdrawTarget)
	if err != nil {
		t.Fatalf("提现申请失败: %v", err)
	}
	if err := e.Withdraw.FundAudit(order.ID, 2, true, "测试通过"); err != nil {
		t.Fatalf("会计复核失败: %v", err)
	}
	return order
}

// ---- 测试要点1：链回滚冲红 ----

func TestPoint1_ChainRollbackRedReverse(t *testing.T) {
	e := testutil.New(t)

	// 充值 500 USDC 入账（区块2打包，推进2个空块使确认数达到3）
	txHash := depositUSDC(t, e, "0xa111111111111111111111111111111111111111", 500)
	e.Mock.ForceAdvanceBlocks(2)
	e.Sync(t)

	total, frozen := e.Balance(t, e.User1ID, model.AssetUSDC)
	if !total.Equal(d(10500)) || !frozen.IsZero() {
		t.Fatalf("充值入账后期望 10500/0, 实际 %s/%s", total, frozen)
	}
	if n := e.Count(t, &model.RechargeOrder{}, "order_status = ?", model.RechargeSuccess); n != 1 {
		t.Fatalf("期望1笔成功充值单, 实际 %d", n)
	}

	// 构造链分叉回滚：丢弃区块2~4（含充值交易）并重出等高空块
	e.Mock.RequestReorg(3)
	e.Sync(t)

	// 校验1：余额回退
	total, frozen = e.Balance(t, e.User1ID, model.AssetUSDC)
	if !total.Equal(d(10000)) || !frozen.IsZero() {
		t.Fatalf("回滚后期望余额回退至 10000/0, 实际 %s/%s", total, frozen)
	}
	// 校验2：订单置 ROLLBACK
	if n := e.Count(t, &model.RechargeOrder{}, "order_status = ?", model.RechargeRollback); n != 1 {
		t.Fatalf("期望1笔ROLLBACK充值单, 实际 %d", n)
	}
	// 校验3：生成 RED_ROLLBACK 冲红流水（金额 -500，post回到10000）
	var redFlow model.FundFlow
	if err := e.DB.Where("account_id = ? AND flow_type = ?", e.User1ID, model.FlowTypeRedRollback).
		First(&redFlow).Error; err != nil {
		t.Fatalf("未找到冲红流水: %v", err)
	}
	if !redFlow.Amount.Equal(d(-500)) {
		t.Fatalf("冲红金额期望 -500, 实际 %s", redFlow.Amount)
	}
	if !redFlow.PostBalance.Equal(d(10000)) {
		t.Fatalf("冲红后post余额期望 10000, 实际 %s", redFlow.PostBalance)
	}
	if !strings.Contains(redFlow.Remark, txHash) && redFlow.TxHash != txHash {
		// 冲红流水应关联原交易哈希
		t.Fatalf("冲红流水未关联原交易哈希: remark=%s tx=%s", redFlow.Remark, redFlow.TxHash)
	}
	// 校验4：生成区块回滚工单（逐单1 + 汇总1）
	if n := e.Count(t, &model.WorkOrder{}, "work_type = ?", model.WorkTypeBlockRollback); n != 2 {
		t.Fatalf("期望2笔BLOCK_ROLLBACK工单(逐单+汇总), 实际 %d", n)
	}
	// 校验5：链事件置 ROLLBACK
	if n := e.Count(t, &model.ChainEventRaw{}, "status = ?", model.EventStatusRollback); n != 1 {
		t.Fatalf("期望1条ROLLBACK事件, 实际 %d", n)
	}
	// 校验6：同步位点——回滚时先重置为回滚前(1)，本轮同步完成后重新追平最新高度(4)
	var sp model.ChainSyncPoint
	if err := e.DB.Where("contract_address = ?", e.Cfg.Chain.Contracts.USDC).First(&sp).Error; err != nil {
		t.Fatalf("查询同步位点失败: %v", err)
	}
	if sp.LastSyncedBlock != 4 {
		t.Fatalf("回滚重新同步后位点应追平最新高度4, 实际 %d", sp.LastSyncedBlock)
	}
	// 追平过程不重复消费已回滚事件（事件仍只有1条，未重复入账）
	if n := e.Count(t, &model.ChainEventRaw{}, "tx_hash = ?", txHash); n != 1 {
		t.Fatalf("重同步后事件期望仍1条, 实际 %d", n)
	}
	// 校验7：冲红流水不允许再次冲红（金融规则）
	err := e.DB.Transaction(func(tx *gorm.DB) error {
		return e.Ledger.Reverse(tx, &redFlow, "TEST", redFlow.ID, "重复冲红")
	})
	if err == nil || !strings.Contains(err.Error(), "再次冲红") {
		t.Fatalf("冲红流水再次冲红应被拒绝, 实际 err=%v", err)
	}
}

// ---- 测试要点2：事件幂等 ----

func TestPoint2_EventIdempotent(t *testing.T) {
	e := testutil.New(t)

	txHash := depositUSDC(t, e, "0xa111111111111111111111111111111111111111", 500)
	e.Mock.ForceAdvanceBlocks(2)
	e.Sync(t)

	if baseTotal, _ := e.Balance(t, e.User1ID, model.AssetUSDC); !baseTotal.Equal(d(10500)) {
		t.Fatal("前置失败：充值未入账")
	}

	// 场景A：模拟RPC重推——复位同步位点后重新同步同一区块区间
	if err := e.DB.Model(&model.ChainSyncPoint{}).
		Where("contract_address = ?", e.Cfg.Chain.Contracts.USDC).
		Update("last_synced_block", 1).Error; err != nil {
		t.Fatalf("复位同步位点失败: %v", err)
	}
	e.Sync(t)

	// 场景B：业务层重复推送同一事件（同 txHash+logIndex 直接再次调用）
	var order model.RechargeOrder
	if err := e.DB.First(&order, "tx_hash = ?", txHash).Error; err != nil {
		t.Fatalf("查询充值单失败: %v", err)
	}
	var ev model.ChainEventRaw
	if err := e.DB.First(&ev, "tx_hash = ?", txHash).Error; err != nil {
		t.Fatalf("查询链事件失败: %v", err)
	}
	if err := e.Recharge.OnDepositEvent(order.TxHash, uint64(order.LogIndex), ev.BlockNumber,
		ev.BlockHash, order.FromAddress, e.Cfg.Chain.HotWalletAddress, order.Amount); err != nil {
		t.Fatalf("重复推送不应报错: %v", err)
	}

	// 校验：订单/事件/入账流水 均仅1条，余额不变
	if n := e.Count(t, &model.RechargeOrder{}, "tx_hash = ?", txHash); n != 1 {
		t.Fatalf("重复推送后充值单期望1, 实际 %d", n)
	}
	if n := e.Count(t, &model.ChainEventRaw{}, "tx_hash = ?", txHash); n != 1 {
		t.Fatalf("重复推送后链事件期望1, 实际 %d", n)
	}
	if n := e.Count(t, &model.FundFlow{}, "biz_type = ? AND flow_type = ?", "RECHARGE_ORDER", model.FlowTypeRecharge); n != 1 {
		t.Fatalf("重复推送后入账流水期望1, 实际 %d", n)
	}
	if dupTotal, _ := e.Balance(t, e.User1ID, model.AssetUSDC); !dupTotal.Equal(d(10500)) {
		t.Fatalf("重复推送导致重复记账: 余额 %s", dupTotal)
	}
}

// ---- 测试要点3：提现并发 ----

func TestPoint3_ConcurrentWithdrawNoOverspend(t *testing.T) {
	e := testutil.New(t)

	// 用户2余额5000，并发20笔每笔500 → 期望恰好10笔成功，10笔因余额不足被拒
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
		t.Fatalf("并发提现期望 10成功/10拒绝, 实际 %d/%d", okCnt, failCnt)
	}
	if !strings.Contains(firstErr, "可用余额不足") {
		t.Fatalf("拒绝原因应为余额不足, 实际: %s", firstErr)
	}
	// 冻结恰好耗尽全部余额且绝不超提
	total, frozen := e.Balance(t, e.User2ID, model.AssetUSDC)
	if !total.Equal(d(5000)) || !frozen.Equal(d(5000)) {
		t.Fatalf("并发后期望 total=5000 frozen=5000, 实际 %s/%s", total, frozen)
	}
	// 成功单据均为待会计复核（小额直通）；失败事务回滚不留单
	if n := e.Count(t, &model.WithdrawOrder{}, "order_status = ?", model.WithdrawAccountAudit); n != 10 {
		t.Fatalf("期望10笔待复核提现单, 实际 %d", n)
	}
	if n := e.Count(t, &model.WithdrawOrder{}, "1=1"); n != 10 {
		t.Fatalf("失败申请应回滚不留单, 实际单据数 %d", n)
	}
	// 每笔成功冻结各产生1条 FREEZE 流水
	if n := e.Count(t, &model.FundFlow{}, "account_id = ? AND flow_type = ?", e.User2ID, model.FlowTypeFreeze); n != 10 {
		t.Fatalf("期望10条冻结流水, 实际 %d", n)
	}
}

// ---- 测试要点4：对账异常 ----

func TestPoint4_ReconciliationMismatchWorkOrder(t *testing.T) {
	e := testutil.New(t)

	// 基线：三大维度全部平账且无差异工单
	for _, ct := range []string{model.CheckTypeCexWallet, model.CheckTypeRwa, model.CheckTypeStableSpecial} {
		rec, err := e.Check.Run(context.Background(), ct)
		if err != nil {
			t.Fatalf("基线对账 %s 失败: %v", ct, err)
		}
		if rec.CheckResult != model.CheckResultEqual {
			t.Fatalf("基线对账 %s 期望 EQUAL, 实际 %s (链=%s 账=%s)", ct, rec.CheckResult, rec.ChainBalance, rec.LedgerBalance)
		}
	}
	if n := e.Count(t, &model.WorkOrder{}, "work_type = ?", model.WorkTypeFundDiff); n != 0 {
		t.Fatalf("基线不应有差异工单, 实际 %d", n)
	}

	// 构造链-台账不一致：直接篡改台账余额（模拟台账少记1000）
	if err := e.DB.Exec(`UPDATE t_account_balance SET total_balance = total_balance - 1000
		WHERE account_id = ? AND asset_symbol = ?`, e.User1ID, model.AssetUSDC).Error; err != nil {
		t.Fatalf("构造差异失败: %v", err)
	}

	rec, err := e.Check.Run(context.Background(), model.CheckTypeCexWallet)
	if err != nil {
		t.Fatalf("对账执行失败: %v", err)
	}
	// 校验1：结果为金额不符，双方余额留痕
	if rec.CheckResult != model.CheckResultAmountNotMatch {
		t.Fatalf("期望 AMOUNT_NOT_MATCH, 实际 %s", rec.CheckResult)
	}
	if !rec.ChainBalance.Equal(d(15000)) || !rec.LedgerBalance.Equal(d(14000)) {
		t.Fatalf("对账快照期望 链=15000 账=14000, 实际 链=%s 账=%s", rec.ChainBalance, rec.LedgerBalance)
	}
	// 校验2：自动生成资金差异工单
	if n := e.Count(t, &model.WorkOrder{}, "work_type = ? AND biz_type = ?", model.WorkTypeFundDiff, "CHECK_RECORD"); n != 1 {
		t.Fatalf("期望1笔对账差异工单, 实际 %d", n)
	}
	// 校验3：禁止自动调账——余额保持篡改值，且未新增任何资金流水
	total, _ := e.Balance(t, e.User1ID, model.AssetUSDC)
	if !total.Equal(d(9000)) {
		t.Fatalf("对账后余额被系统改动(禁止自动调账): %s", total)
	}
	if n := e.Count(t, &model.FundFlow{}, "account_id = ?", e.User1ID); n != 1 {
		t.Fatalf("对账不应产生流水(仅SEED1条), 实际 %d", n)
	}
}

// ---- 测试要点5：资金流水完整性 ----

func TestPoint5_FundFlowIntegrity(t *testing.T) {
	e := testutil.New(t)

	// 完整链路：充值500入账 → 提现300广播上链并确认
	depositUSDC(t, e, "0xa111111111111111111111111111111111111111", 500)
	e.Mock.ForceAdvanceBlocks(2)
	e.Sync(t)

	order := applyAndAudit(t, e, e.User1ID, d(300))
	e.Mock.ForceAdvanceBlocks(2)
	e.Sync(t)

	// 提现终态成功
	var wo model.WithdrawOrder
	if err := e.DB.First(&wo, "id = ?", order.ID).Error; err != nil {
		t.Fatal(err)
	}
	if wo.OrderStatus != model.WithdrawSuccess {
		t.Fatalf("提现单期望 SUCCESS, 实际 %s (fail=%s)", wo.OrderStatus, wo.FailReason)
	}
	total, frozen := e.Balance(t, e.User1ID, model.AssetUSDC)
	if !total.Equal(d(10200)) || !frozen.IsZero() {
		t.Fatalf("提现后期望 10200/0, 实际 %s/%s", total, frozen)
	}

	// 校验1：每笔资金操作必有流水（SEED入账/充值/冻结/提现扣款 = 4条）
	flows := e.Flows(t, e.User1ID, model.AssetUSDC)
	if len(flows) != 4 {
		t.Fatalf("期望4条流水(SEED/充值/冻结/提现), 实际 %d", len(flows))
	}
	wantTypes := []string{model.FlowTypeRecharge, model.FlowTypeRecharge, model.FlowTypeFreeze, model.FlowTypeWithdraw}
	for i, f := range flows {
		if f.FlowType != wantTypes[i] {
			t.Fatalf("第%d条流水类型期望 %s, 实际 %s", i+1, wantTypes[i], f.FlowType)
		}
	}
	// 校验2：pre/post 链式连续 + post = pre + amount（冻结类 post = pre）
	seen := map[string]bool{}
	for i, f := range flows {
		if seen[f.FlowNo] {
			t.Fatalf("流水号重复: %s", f.FlowNo)
		}
		seen[f.FlowNo] = true
		if i == 0 {
			if !f.PreBalance.IsZero() {
				t.Fatalf("首条流水pre期望0, 实际 %s", f.PreBalance)
			}
		} else if !f.PreBalance.Equal(flows[i-1].PostBalance) {
			t.Fatalf("流水链断裂: 第%d条pre=%s 与上条post=%s 不一致", i+1, f.PreBalance, flows[i-1].PostBalance)
		}
		switch f.FlowType {
		case model.FlowTypeFreeze, model.FlowTypeUnfreeze:
			if !f.PostBalance.Equal(f.PreBalance) {
				t.Fatalf("冻结类流水post应等于pre: %s -> %s", f.PreBalance, f.PostBalance)
			}
		default:
			if !f.PostBalance.Equal(f.PreBalance.Add(f.Amount)) {
				t.Fatalf("余额类流水 post != pre + amount: pre=%s amount=%s post=%s", f.PreBalance, f.Amount, f.PostBalance)
			}
		}
	}
	// 校验3：末条 post == 当前总余额（重放结果与台账一致）
	if !flows[len(flows)-1].PostBalance.Equal(total) {
		t.Fatalf("流水重放余额 %s 与台账余额 %s 不一致", flows[len(flows)-1].PostBalance, total)
	}
	// 校验4：提现链上事件金额校验通过，无差异工单
	if n := e.Count(t, &model.WorkOrder{}, "work_type = ?", model.WorkTypeFundDiff); n != 0 {
		t.Fatalf("链上事件与单据一致，不应有差异工单, 实际 %d", n)
	}
	// 校验5：历史流水DB层禁止修改（触发器兜底）
	err := e.DB.Exec(`UPDATE t_fund_flow SET amount = 999 WHERE id = ?`, flows[0].ID).Error
	if err == nil || !strings.Contains(err.Error(), "只允许插入") {
		t.Fatalf("历史流水UPDATE应被触发器拦截, 实际 err=%v", err)
	}
}

// ---- 测试要点6：交易pending超时 ----

func TestPoint6_PendingTimeoutFrozenAndCancel(t *testing.T) {
	e := testutil.New(t)

	// 提现500并广播（不触发状态推进，模拟长时间pending）
	order := applyAndAudit(t, e, e.User2ID, d(500))
	var btx model.ChainBroadcastTx
	if err := e.DB.First(&btx, "biz_id = ? AND biz_type = ?", order.ID, model.BizTypeWithdraw).Error; err != nil {
		t.Fatalf("查询广播交易失败: %v", err)
	}
	if btx.TxStatus != model.TxStatusBroadcasted || btx.TxHash == "" {
		t.Fatalf("广播记录期望BROADCASTED且已上链, 实际 status=%s tx=%s", btx.TxStatus, btx.TxHash)
	}
	total, frozen := e.Balance(t, e.User2ID, model.AssetUSDC)
	if !total.Equal(d(5000)) || !frozen.Equal(d(500)) {
		t.Fatalf("广播后期望 total=5000 frozen=500, 实际 %s/%s", total, frozen)
	}

	// 触发pending超时扫描（负超时阈值 → 立即命中）
	if err := e.GW.ScanTimeout(-1 * time.Second); err != nil {
		t.Fatalf("超时扫描失败: %v", err)
	}

	// 校验1：广播记录与业务单据状态变更为 PENDING_TIMEOUT
	if err := e.DB.First(&btx, btx.ID).Error; err != nil {
		t.Fatal(err)
	}
	if btx.TxStatus != model.TxStatusPendingTimeout {
		t.Fatalf("广播记录期望PENDING_TIMEOUT, 实际 %s", btx.TxStatus)
	}
	var wo2 model.WithdrawOrder
	if err := e.DB.First(&wo2, order.ID).Error; err != nil {
		t.Fatal(err)
	}
	if wo2.OrderStatus != model.WithdrawPendingTimeout {
		t.Fatalf("提现单期望PENDING_TIMEOUT, 实际 %s", wo2.OrderStatus)
	}
	// 校验2：告警工单已生成
	if n := e.Count(t, &model.WorkOrder{}, "work_type = ? AND biz_id = ?", model.WorkTypeWithdrawFail, order.ID); n != 1 {
		t.Fatalf("期望1笔超时告警工单, 实际 %d", n)
	}
	// 校验3：人工决策前资金保持冻结
	_, frozen = e.Balance(t, e.User2ID, model.AssetUSDC)
	if !frozen.Equal(d(500)) {
		t.Fatalf("超时后资金应保持冻结500, 实际 %s", frozen)
	}

	// 人工撤销：解冻 + 单据置失败
	if err := e.Withdraw.Cancel(order.ID, 3); err != nil {
		t.Fatalf("人工撤销失败: %v", err)
	}
	total, frozen = e.Balance(t, e.User2ID, model.AssetUSDC)
	if !total.Equal(d(5000)) || !frozen.IsZero() {
		t.Fatalf("撤销后期望 total=5000 frozen=0, 实际 %s/%s", total, frozen)
	}
	if n := e.Count(t, &model.WithdrawOrder{}, "id = ? AND order_status = ?", order.ID, model.WithdrawFailed); n != 1 {
		t.Fatalf("撤销后单据期望FAILED, 实际 %d", n)
	}
	// 解冻产生 UNFREEZE 流水
	if n := e.Count(t, &model.FundFlow{}, "account_id = ? AND flow_type = ?", e.User2ID, model.FlowTypeUnfreeze); n != 1 {
		t.Fatalf("期望1条解冻流水, 实际 %d", n)
	}
}
