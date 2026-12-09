package u

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// GenOrderNo 生成业务单号：前缀 + yyyyMMddHHmmss + 8位随机
// 例：WD202610031530451a2b3c4d5
func GenOrderNo(prefix string) string {
	ts := time.Now().Format("20060102150405")
	randSuffix := make([]byte, 4)
	_, _ = rand.Read(randSuffix)
	return fmt.Sprintf("%s%s%s", prefix, ts, hex.EncodeToString(randSuffix))
}

// 单号前缀约定
const (
	PrefixRecharge  = "RCH" // 充值单（链事件生成）
	PrefixWithdraw  = "WD"  // 提现单
	PrefixRwaAsset  = "RWA"  // RWA资产登记单
	PrefixRwaIssue  = "ISS"  // RWA凭证发行单
	PrefixRwaRedeem = "RED"  // 赎回兑付申请
	PrefixSettle    = "STL"  // 稳定币结算单
	PrefixCheck     = "CHK"  // 对账记录
	PrefixWorkOrder = "WKO"  // 工单
	PrefixFlowNo    = "FLW"  // 资金流水号
)

// GenFlowNo 生成全局唯一流水号：前缀 + 毫秒时间戳 + 8位随机（高并发安全）
func GenFlowNo() string {
	ts := strings.Replace(time.Now().Format("20060102150405.000"), ".", "", 1)
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return fmt.Sprintf("FLW%s%s", ts, hex.EncodeToString(b))
}

// NormalizeAddress 链地址统一小写
func NormalizeAddress(addr string) string { return strings.ToLower(strings.TrimSpace(addr)) }

// ValidAddress 简单校验 EVM 地址格式（0x + 40 hex）
func ValidAddress(addr string) bool {
	addr = strings.TrimSpace(addr)
	if len(addr) != 42 || !strings.HasPrefix(addr, "0x") {
		return false
	}
	_, err := hex.DecodeString(addr[2:])
	return err == nil
}
