package u

import (
	"strings"
	"sync"
	"testing"
)

// 并发生成单号：前缀正确且全局唯一（同一秒内高并发）
func TestGenOrderNoUniqueness(t *testing.T) {
	const n = 2000
	ch := make(chan string, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ch <- GenOrderNo("WD")
		}()
	}
	wg.Wait()
	close(ch)

	seen := make(map[string]bool, n)
	for s := range ch {
		if !strings.HasPrefix(s, "WD") {
			t.Fatalf("单号前缀错误: %s", s)
		}
		if seen[s] {
			t.Fatalf("单号重复: %s", s)
		}
		seen[s] = true
	}
}

func TestGenFlowNoUniqueness(t *testing.T) {
	const n = 2000
	ch := make(chan string, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ch <- GenFlowNo()
		}()
	}
	wg.Wait()
	close(ch)

	seen := make(map[string]bool, n)
	for s := range ch {
		if !strings.HasPrefix(s, "FLW") {
			t.Fatalf("流水号前缀错误: %s", s)
		}
		if seen[s] {
			t.Fatalf("流水号重复: %s", s)
		}
		seen[s] = true
	}
}

func TestValidAddress(t *testing.T) {
	valid := []string{
		"0x1111111111111111111111111111111111111111",
		"0xAABBCCDDEEFF00112233445566778899aabbccdd",
	}
	for _, a := range valid {
		if !ValidAddress(a) {
			t.Errorf("合法地址被误判: %s", a)
		}
	}
	invalid := []string{
		"",
		"0x123",                                   // 长度不足
		"111111111111111111111111111111111111111", // 缺0x前缀
		"0xzz111111111111111111111111111111111111", // 非hex字符
		"0x11111111111111111111111111111111111111",  // 41位
	}
	for _, a := range invalid {
		if ValidAddress(a) {
			t.Errorf("非法地址被放行: %s", a)
		}
	}
}

func TestNormalizeAddress(t *testing.T) {
	if got := NormalizeAddress(" 0xABCDEF0000000000000000000000000000000001 "); got != "0xabcdef0000000000000000000000000000000001" {
		t.Fatalf("归一化错误: %s", got)
	}
}
