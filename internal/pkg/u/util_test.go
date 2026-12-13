package u

import (
	"strings"
	"sync"
	"testing"
)

// Concurrent order-number generation: correct prefix and globally unique (high concurrency within the same second)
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
			t.Fatalf("wrong order number prefix: %s", s)
		}
		if seen[s] {
			t.Fatalf("duplicate order number: %s", s)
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
			t.Fatalf("wrong flow number prefix: %s", s)
		}
		if seen[s] {
			t.Fatalf("duplicate flow number: %s", s)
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
			t.Errorf("valid address rejected: %s", a)
		}
	}
	invalid := []string{
		"",
		"0x123", // too short
		"111111111111111111111111111111111111111",  // missing 0x prefix
		"0xzz111111111111111111111111111111111111", // non-hex characters
		"0x11111111111111111111111111111111111111", // 41 chars
	}
	for _, a := range invalid {
		if ValidAddress(a) {
			t.Errorf("invalid address accepted: %s", a)
		}
	}
}

func TestNormalizeAddress(t *testing.T) {
	if got := NormalizeAddress(" 0xABCDEF0000000000000000000000000000000001 "); got != "0xabcdef0000000000000000000000000000000001" {
		t.Fatalf("unexpected normalization result: %s", got)
	}
}
