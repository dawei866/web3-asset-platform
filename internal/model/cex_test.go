package model

import "testing"

// TestCanWithdrawTransit withdrawal state machine transition guard: legal allowed / illegal rejected
func TestCanWithdrawTransit(t *testing.T) {
	// legal transitions (within the whitelist)
	legal := [][2]string{
		{WithdrawDraft, WithdrawRiskAudit},             // draft→risk audit
		{WithdrawDraft, WithdrawAccountAudit},          // draft→accountant review (small amounts directly)
		{WithdrawRiskAudit, WithdrawAccountAudit},      // risk control approved
		{WithdrawRiskAudit, WithdrawFailed},            // risk control rejected
		{WithdrawAccountAudit, WithdrawBroadcasting},   // accountant approved→broadcast
		{WithdrawAccountAudit, WithdrawFailed},         // accountant rejected
		{WithdrawBroadcasting, WithdrawSuccess},        // on-chain success
		{WithdrawBroadcasting, WithdrawFailed},         // on-chain failure
		{WithdrawBroadcasting, WithdrawPendingTimeout}, // on-chain timeout
		{WithdrawPendingTimeout, WithdrawBroadcasting}, // manual re-broadcast
		{WithdrawPendingTimeout, WithdrawFailed},       // manual cancel
	}
	for _, p := range legal {
		if !CanWithdrawTransit(p[0], p[1]) {
			t.Errorf("legal transition rejected: %s → %s", p[0], p[1])
		}
	}

	// illegal transitions (skipping levels / terminal rollback / timeout straight to success)
	illegal := [][2]string{
		{WithdrawDraft, WithdrawSuccess},          // draft straight to success
		{WithdrawRiskAudit, WithdrawSuccess},      // success without review
		{WithdrawRiskAudit, WithdrawBroadcasting}, // skipping accountant review
		{WithdrawAccountAudit, WithdrawSuccess},   // success without broadcast
		{WithdrawPendingTimeout, WithdrawSuccess}, // success without manual decision after timeout
		{WithdrawSuccess, WithdrawFailed},         // terminal rollback
		{WithdrawFailed, WithdrawBroadcasting},    // failed order re-broadcast
	}
	for _, p := range illegal {
		if CanWithdrawTransit(p[0], p[1]) {
			t.Errorf("illegal transition allowed: %s → %s", p[0], p[1])
		}
	}
}
