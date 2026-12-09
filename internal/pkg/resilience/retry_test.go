package resilience

import (
	"errors"
	"testing"
	"time"
)

// TestDoRetryUntilSuccess 前两次失败第三次成功：应返回 nil 且恰好执行3次
func TestDoRetryUntilSuccess(t *testing.T) {
	calls := 0
	err := Do(3, time.Millisecond, func() error {
		calls++
		if calls < 3 {
			return errors.New("rpc timeout")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("重试后应成功: %v", err)
	}
	if calls != 3 {
		t.Fatalf("应调用3次, 实际 %d", calls)
	}
}

// TestDoAllFail 全部失败：返回最后一次错误
func TestDoAllFail(t *testing.T) {
	calls := 0
	err := Do(3, time.Millisecond, func() error {
		calls++
		return errors.New("down")
	})
	if err == nil {
		t.Fatal("全部失败应返回错误")
	}
	if calls != 3 {
		t.Fatalf("应调用3次, 实际 %d", calls)
	}
}

// TestCircuitOpenAndRecover 熔断器状态机：连续失败打开 → 冷却后半开放行 → 试探成功闭合
func TestCircuitOpenAndRecover(t *testing.T) {
	c := NewCircuit(3, 20*time.Millisecond)

	// 阈值前：仍放行
	for i := 0; i < 2; i++ {
		if !c.Allow() {
			t.Fatal("CLOSED 状态应放行")
		}
		c.Record(false)
	}
	if c.State() != StateClosed {
		t.Fatalf("2次失败不应熔断, 状态=%s", c.State())
	}
	// 第3次失败：打开
	c.Record(false)
	if c.State() != StateOpen {
		t.Fatalf("3次失败应熔断, 状态=%s", c.State())
	}
	if c.Allow() {
		t.Fatal("OPEN 且冷却未到应拒绝")
	}
	// 冷却期满：半开放行试探，成功则闭合
	time.Sleep(25 * time.Millisecond)
	if !c.Allow() {
		t.Fatal("冷却后应进入半开放行")
	}
	if c.State() != StateHalfOpen {
		t.Fatalf("应处于 HALF_OPEN, 状态=%s", c.State())
	}
	c.Record(true)
	if c.State() != StateClosed {
		t.Fatalf("试探成功应闭合, 状态=%s", c.State())
	}
	// 成功后失败计数归零：再次熔断需重新累计
	c.Record(false)
	if c.State() != StateClosed {
		t.Fatal("闭合后单次失败不应立即熔断")
	}
}

// TestCircuitHalfOpenFailAgain 半开试探失败：重新打开
func TestCircuitHalfOpenFailAgain(t *testing.T) {
	c := NewCircuit(1, 10*time.Millisecond)
	c.Record(false) // 阈值1：立即打开
	time.Sleep(15 * time.Millisecond)
	if !c.Allow() {
		t.Fatal("冷却后应放行试探")
	}
	c.Record(false) // 试探失败 → 重新打开
	if c.State() != StateOpen {
		t.Fatalf("半开试探失败应重新打开, 状态=%s", c.State())
	}
}
