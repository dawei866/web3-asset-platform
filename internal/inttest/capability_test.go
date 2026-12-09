// 新增中台能力集成测试：地址风险标签 + 后台动态配置热更新
// （对应需求文档 §3.4.3 风险标签、§8.3 后台可配置）
package inttest

import (
	"strings"
	"testing"

	bizerr "web3-asset-platform/internal/pkg/e"
	"web3-asset-platform/internal/model"
	"web3-asset-platform/internal/pkg/sysconf"
	"web3-asset-platform/internal/testutil"
)

// ---- 能力1：地址风险标签 ----

// TestCapability_RiskTag 风险标签分级处置：
//   - BLACK  → 提现申请直接拒绝
//   - FREEZE → 强制转人工风控审核 + RISK_ALERT 预警工单
func TestCapability_RiskTag(t *testing.T) {
	e := testutil.New(t)

	freezeAddr := "0x" + strings.Repeat("dd", 20)
	// 添加 FREEZE 标签地址
	if err := e.Risk.AddBlacklist(e.Cfg.Chain.ChainID, freezeAddr, model.RiskTagFreeze, "测试冻结预警", 1); err != nil {
		t.Fatalf("添加FREEZE地址失败: %v", err)
	}

	// FREEZE：不拒绝，但强制人工审核 + 预警工单
	order, err := e.Withdraw.Apply(e.User1ID, model.AssetUSDC, d(100), freezeAddr)
	if err != nil {
		t.Fatalf("FREEZE标签不应直接拒绝: %v", err)
	}
	if order.OrderStatus != model.WithdrawRiskAudit {
		t.Fatalf("FREEZE标签应强制转人工风控审核, 实际状态=%s", order.OrderStatus)
	}
	if n := e.Count(t, &model.WorkOrder{}, "work_type = ?", model.WorkTypeRiskAlert); n != 1 {
		t.Fatalf("期望1笔RISK_ALERT预警工单, 实际 %d", n)
	}
	// 风控拒绝 → 解冻回退
	if err := e.Withdraw.RiskAudit(order.ID, 3, false, "风险标签拒绝"); err != nil {
		t.Fatalf("风控审核失败: %v", err)
	}
	total, frozen := e.Balance(t, e.User1ID, model.AssetUSDC)
	if !total.Equal(d(10000)) || !frozen.IsZero() {
		t.Fatalf("拒绝后应解冻回退 10000/0, 实际 %s/%s", total, frozen)
	}

	// BLACK：直接拒绝（seed 演示黑名单地址）
	_, err = e.Withdraw.Apply(e.User1ID, model.AssetUSDC, d(100), "0x9999999999999999999999999999999999999999")
	if err == nil {
		t.Fatal("BLACK标签应直接拒绝")
	}
	bizErr, ok := err.(*bizerr.BizError)
	if !ok || bizErr.Code != bizerr.CodeRiskRejected {
		t.Fatalf("应返回风控拦截错误, 实际: %v", err)
	}

	// 非名单地址：正常直通会计复核
	order2, err := e.Withdraw.Apply(e.User1ID, model.AssetUSDC, d(100), withdrawTarget)
	if err != nil {
		t.Fatalf("正常地址申请失败: %v", err)
	}
	if order2.OrderStatus != model.WithdrawAccountAudit {
		t.Fatalf("小额正常提现应直通会计复核, 实际状态=%s", order2.OrderStatus)
	}
}

// ---- 能力2：后台动态配置热更新 ----

// TestCapability_DynamicLimits 后台修改单笔提现限额即时生效（无需重启）
func TestCapability_DynamicLimits(t *testing.T) {
	e := testutil.New(t)

	// 默认限额 10000：申请 3000 直通会计复核
	order, err := e.Withdraw.Apply(e.User1ID, model.AssetUSDC, d(3000), withdrawTarget)
	if err != nil {
		t.Fatalf("默认限额下申请失败: %v", err)
	}
	if order.OrderStatus != model.WithdrawAccountAudit {
		t.Fatalf("默认限额3000应直通会计复核, 实际=%s", order.OrderStatus)
	}
	_ = e.Withdraw.RiskAudit(order.ID, 3, false, "回收")
	_ = e.Withdraw.FundAudit(order.ID, 2, false, "回收")

	// 后台将单笔限额调低为 2000：同一笔 3000 转人工风控审核
	if err := e.Sys.Set(sysconf.KeyWithdrawSingleLimit, "2000", "测试调低限额"); err != nil {
		t.Fatalf("写动态配置失败: %v", err)
	}
	order2, err := e.Withdraw.Apply(e.User1ID, model.AssetUSDC, d(3000), withdrawTarget)
	if err != nil {
		t.Fatalf("新限额下申请失败: %v", err)
	}
	if order2.OrderStatus != model.WithdrawRiskAudit {
		t.Fatalf("超过动态限额应转人工, 实际状态=%s", order2.OrderStatus)
	}
	// 读回校验
	if v := e.Sys.Get(sysconf.KeyWithdrawSingleLimit, ""); v != "2000" {
		t.Fatalf("动态配置读回不符: %s", v)
	}
}

// TestCapability_DynamicConfirmThreshold 后台修改区块确认阈值即时生效（新订单快照新阈值）
func TestCapability_DynamicConfirmThreshold(t *testing.T) {
	e := testutil.New(t)

	// 后台将确认阈值从 3 调为 2
	if err := e.Sys.Set(sysconf.KeyConfirmThreshold, "2", "测试调低确认阈值"); err != nil {
		t.Fatalf("写动态配置失败: %v", err)
	}

	// 充值 100：新订单按新阈值快照
	depositUSDC(t, e, "0xa111111111111111111111111111111111111111", 100)
	e.Sync(t)
	var ro model.RechargeOrder
	if err := e.DB.First(&ro, "target_account_id = ?", e.User1ID).Error; err != nil {
		t.Fatalf("查询充值单失败: %v", err)
	}
	if ro.ConfirmThreshold != 2 {
		t.Fatalf("新订单应快照动态阈值2, 实际 %d", ro.ConfirmThreshold)
	}

	// 推进1个空块：确认数=2 达动态阈值 → 入账（旧阈值3需推进2个空块）
	e.Mock.ForceAdvanceBlocks(1)
	e.Sync(t)
	if n := e.Count(t, &model.RechargeOrder{}, "order_status = ?", model.RechargeSuccess); n != 1 {
		t.Fatal("动态阈值下确认数2应入账")
	}
	total, _ := e.Balance(t, e.User1ID, model.AssetUSDC)
	if !total.Equal(d(10100)) {
		t.Fatalf("入账后期望 10100, 实际 %s", total)
	}
}
