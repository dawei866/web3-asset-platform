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
		t.Fatal("解析应成功")
	}
	if gotFrom != from {
		t.Fatalf("from 期望 %s, 实际 %s", from, gotFrom)
	}
	if gotTo != to {
		t.Fatalf("to 期望 %s, 实际 %s", to, gotTo)
	}
	if gotValue.Cmp(amount) != 0 {
		t.Fatalf("value 期望 %s, 实际 %s", amount, gotValue)
	}
}

func TestParseTransferInvalid(t *testing.T) {
	if _, _, _, ok := ParseTransfer([]string{Topic0Transfer}, nil); ok {
		t.Fatal("topics不足应返回 ok=false")
	}
	if _, _, _, ok := ParseTransfer(nil, []byte{1}); ok {
		t.Fatal("空topics应返回 ok=false")
	}
}

// 地址↔topic 往返一致（长度恰为40位hex）
func TestTopicToAddress(t *testing.T) {
	addr := "0xabc" + strings.Repeat("0", 35) + "01"
	if len(addr) != 42 {
		t.Fatalf("测试地址长度错误: %d", len(addr))
	}
	if got := TopicToAddress(addressToTopic(addr)); got != addr {
		t.Fatalf("topic往返期望 %s, 实际 %s", addr, got)
	}
}

// 兼容真实链 66 字符标准 topic（0x + 64位hex）
func TestTopicToAddressStandardTopic(t *testing.T) {
	addr := "0x" + strings.Repeat("a", 40)
	topic := "0x" + strings.Repeat("0", 24) + strings.Repeat("a", 40)
	if got := TopicToAddress(topic); got != addr {
		t.Fatalf("标准topic解析期望 %s, 实际 %s", addr, got)
	}
}
