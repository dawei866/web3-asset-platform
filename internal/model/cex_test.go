package model

import "testing"

// TestCanWithdrawTransit 提现状态机流转守卫：合法放行 / 非法拒绝
func TestCanWithdrawTransit(t *testing.T) {
	// 合法流转（白名单内）
	legal := [][2]string{
		{WithdrawDraft, WithdrawRiskAudit},        // 草稿→风控初审
		{WithdrawDraft, WithdrawAccountAudit},     // 草稿→会计复核（小额直入）
		{WithdrawRiskAudit, WithdrawAccountAudit}, // 风控通过
		{WithdrawRiskAudit, WithdrawFailed},       // 风控拒绝
		{WithdrawAccountAudit, WithdrawBroadcasting}, // 会计通过→广播
		{WithdrawAccountAudit, WithdrawFailed},    // 会计拒绝
		{WithdrawBroadcasting, WithdrawSuccess},   // 链上成功
		{WithdrawBroadcasting, WithdrawFailed},    // 链上失败
		{WithdrawBroadcasting, WithdrawPendingTimeout}, // 链上超时
		{WithdrawPendingTimeout, WithdrawBroadcasting}, // 人工重广播
		{WithdrawPendingTimeout, WithdrawFailed},  // 人工撤销
	}
	for _, p := range legal {
		if !CanWithdrawTransit(p[0], p[1]) {
			t.Errorf("合法流转被拒绝: %s → %s", p[0], p[1])
		}
	}

	// 非法流转（跳级 / 终态回退 / 超时直接成功）
	illegal := [][2]string{
		{WithdrawDraft, WithdrawSuccess},          // 草稿直跳成功
		{WithdrawRiskAudit, WithdrawSuccess},      // 未复核直接成功
		{WithdrawRiskAudit, WithdrawBroadcasting}, // 跳过会计复核
		{WithdrawAccountAudit, WithdrawSuccess},   // 未广播直接成功
		{WithdrawPendingTimeout, WithdrawSuccess}, // 超时未人工决策直接成功
		{WithdrawSuccess, WithdrawFailed},         // 终态回退
		{WithdrawFailed, WithdrawBroadcasting},    // 失败单重新广播
	}
	for _, p := range illegal {
		if CanWithdrawTransit(p[0], p[1]) {
			t.Errorf("非法流转被放行: %s → %s", p[0], p[1])
		}
	}
}
