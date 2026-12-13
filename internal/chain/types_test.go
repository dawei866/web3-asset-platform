package chain

import (
	"math/big"
	"strings"
	"testing"
)

func TestParseTransfer(t *testing.T) {
	from := "0x" + strings.Repeat("a", 40)
	to := "0x" + strings.Repeat("b", 40)
	amount := big.NewInt(123456789)
	topics := []string{Topic0Transfer, addressToTopic(from), addressToTopic(to)}
	data := padBytes(amount.Bytes())

	gotFrom, gotTo, gotValue, ok := ParseTransfer(topics, data)
	if !ok {
		t.Fatal("parsing should succeed")
	}
	if gotFrom != from {
		t.Fatalf("from expected %s, got %s", from, gotFrom)
	}
	if gotTo != to {
		t.Fatalf("to expected %s, got %s", to, gotTo)
	}
	if gotValue.Cmp(amount) != 0 {
		t.Fatalf("value expected %s, got %s", amount, gotValue)
	}
}

func TestParseTransferInvalid(t *testing.T) {
	if _, _, _, ok := ParseTransfer([]string{Topic0Transfer}, nil); ok {
		t.Fatal("insufficient topics should return ok=false")
	}
	if _, _, _, ok := ParseTransfer(nil, []byte{1}); ok {
		t.Fatal("empty topics should return ok=false")
	}
}

// address↔topic round trip (length exactly 40 hex chars)
func TestTopicToAddress(t *testing.T) {
	addr := "0xabc" + strings.Repeat("0", 35) + "01"
	if len(addr) != 42 {
		t.Fatalf("wrong test address length: %d", len(addr))
	}
	if got := TopicToAddress(addressToTopic(addr)); got != addr {
		t.Fatalf("topic round trip expected %s, got %s", addr, got)
	}
}

// compatible with real-chain 66-char standard topics (0x + 64 hex chars)
func TestTopicToAddressStandardTopic(t *testing.T) {
	addr := "0x" + strings.Repeat("a", 40)
	topic := "0x" + strings.Repeat("0", 24) + strings.Repeat("a", 40)
	if got := TopicToAddress(topic); got != addr {
		t.Fatalf("standard topic parsing expected %s, got %s", addr, got)
	}
}
