// Package resilience 重试与熔断：RPC 不稳定场景的容错底座（需求：重试策略+熔断，避免节点故障放大）
package resilience

import (
	"time"
)

// Do 指数退避重试：fn 返回 nil 即成功停止；attempts 为总尝试次数（含首次）
// baseDelay 为首次重试前等待时长，之后每次翻倍
func Do(attempts int, baseDelay time.Duration, fn func() error) error {
	if attempts < 1 {
		attempts = 1
	}
	var err error
	for i := 0; i < attempts; i++ {
		if err = fn(); err == nil {
			return nil
		}
		if i < attempts-1 {
			time.Sleep(baseDelay << uint(i)) // 200ms, 400ms, 800ms...
		}
	}
	return err
}

// 熔断器状态
const (
	StateClosed = "CLOSED"     // 正常放行
	StateOpen    = "OPEN"      // 熔断打开（拒绝请求）
	StateHalfOpen = "HALF_OPEN" // 半开（放行试探）
)

// Circuit 简单熔断器：连续失败达阈值打开，冷却期满进入半开放行一次试探；
// 试探成功闭合，失败重新打开。适用于区块轮询等周期性外部调用。
type Circuit struct {
	failThreshold int           // 连续失败阈值
	cooldown      time.Duration // 打开后冷却时长
	state         string
	fails         int
	openedAt      time.Time
}

// NewCircuit 构造熔断器
func NewCircuit(failThreshold int, cooldown time.Duration) *Circuit {
	if failThreshold < 1 {
		failThreshold = 5
	}
	return &Circuit{failThreshold: failThreshold, cooldown: cooldown, state: StateClosed}
}

// State 当前状态
func (c *Circuit) State() string { return c.state }

// Fails 当前连续失败计数（观测用）
func (c *Circuit) Fails() int { return c.fails }

// Allow 是否放行本轮调用（OPEN 且冷却未到 → 拒绝；冷却到 → 半开放行试探）
func (c *Circuit) Allow() bool {
	switch c.state {
	case StateOpen:
		if time.Since(c.openedAt) >= c.cooldown {
			c.state = StateHalfOpen
			return true
		}
		return false
	default: // CLOSED / HALF_OPEN
		return true
	}
}

// Record 上报一次调用结果：成功闭合归零；失败计数，达阈值打开
func (c *Circuit) Record(ok bool) {
	if ok {
		c.fails = 0
		c.state = StateClosed
		return
	}
	c.fails++
	if c.state == StateHalfOpen || c.fails >= c.failThreshold {
		c.state = StateOpen
		c.openedAt = time.Now()
	}
}
