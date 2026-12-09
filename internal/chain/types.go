// Package chain 链交互统一抽象层。
// 对上层（索引器/交易网关/对账中心）屏蔽具体链实现：
//   - MockChain：内置内存模拟链（本地开发/测试/演示，无需真实节点）
//   - EthClient：go-ethereum 真实 RPC 实现（Sepolia 等公链）
package chain

import (
	"context"
	"encoding/hex"
	"math/big"
	"strings"
)

// 事件与地址常量
const (
	// Topic0Transfer ERC20/ERC721 Transfer 事件签名（两者 topic0 相同）
	Topic0Transfer = "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"
	// AddressZero 零地址（mint 来源 / burn 去向）
	AddressZero = "0x0000000000000000000000000000000000000000"
)

// ChainLog 统一链事件日志结构
type ChainLog struct {
	BlockNumber uint64
	BlockHash   string
	TxHash      string
	LogIndex    uint
	Address     string   // 事件所在合约地址（小写）
	Topics      []string // topic0=签名, topic1=from, topic2=to
	Data        []byte   // ERC20=金额; ERC721=tokenId
}

// BlockHeader 区块头（链回滚检测用）
type BlockHeader struct {
	Number uint64
	Hash   string
}

// TxReceipt 交易回执
type TxReceipt struct {
	TxHash      string
	BlockNumber uint64
	BlockHash   string
	Status      uint64 // 1=成功 0=失败
}

// Client 链客户端统一接口
type Client interface {
	// 基础查询
	ChainID(ctx context.Context) (int64, error)
	BlockNumber(ctx context.Context) (uint64, error)                            // 最新区块高度
	HeaderByNumber(ctx context.Context, number uint64) (*BlockHeader, error)   // 指定高度区块头
	FilterLogs(ctx context.Context, fromBlock, toBlock uint64, address string) ([]ChainLog, error)
	// 按合约地址过滤区间日志
	TxReceipt(ctx context.Context, txHash string) (*TxReceipt, bool, error)     // found=false 表示尚未打包

	// 余额与供给（对账中心使用）
	ERC20BalanceOf(ctx context.Context, contract, address string) (*big.Int, error)
	NFTTotalSupply(ctx context.Context, contract string) (*big.Int, error)
	NFTOwnerOf(ctx context.Context, contract string, tokenID *big.Int) (string, error) // 赎回时校验链上凭证所有权

	// 交易提交（交易网关使用），返回交易哈希
	SubmitERC20Transfer(ctx context.Context, from, to, contract string, amount *big.Int) (string, error)
	SubmitMintNFT(ctx context.Context, contract, to string, tokenID *big.Int) (string, error)
	SubmitBurnNFT(ctx context.Context, contract string, tokenID *big.Int) (string, error)
}

// MockController mock 链专用控制接口（仅 mock driver 下非空）
type MockController interface {
	// SimulateDeposit 模拟用户向平台热钱包充值（被动充值事件源）
	SimulateDeposit(from, to, contract string, amount *big.Int) (string, error)
	// RequestReorg 模拟链分叉回滚：丢弃最近 depth 个区块并重新出等高空块
	RequestReorg(depth int)
	// FailNextTx 使下一笔提交的交易在链上执行失败（测试异常场景）
	FailNextTx()
	// ForceAdvanceBlocks 强制追加 n 个空块（测试辅助：推进确认数）
	ForceAdvanceBlocks(n int)
}

// ParseTransfer 解析 Transfer 事件，双标准兼容：
//   - ERC20 风格：topics[1]=from, topics[2]=to, value 编码在 data
//   - ERC721 风格：topics[3]=tokenId（indexed），data 为空
func ParseTransfer(topics []string, data []byte) (from, to string, value *big.Int, ok bool) {
	if len(topics) < 3 {
		return "", "", nil, false
	}
	from = TopicToAddress(topics[1])
	to = TopicToAddress(topics[2])
	if len(topics) >= 4 {
		value = new(big.Int).SetBytes(hexToBytes(topics[3])) // ERC721: tokenId 为第三个 indexed 参数
	} else {
		value = new(big.Int).SetBytes(data) // ERC20: value 在 data
	}
	return from, to, value, true
}

// hexToBytes 0x hex 转字节（异常返回空切片，value 落 0）
func hexToBytes(h string) []byte {
	b, err := hex.DecodeString(strings.TrimPrefix(strings.ToLower(h), "0x"))
	if err != nil {
		return nil
	}
	return b
}

// TopicToAddress topic 还原为 0x 地址（小写，取hex末40位，兼容任意填充长度）
func TopicToAddress(topic string) string {
	t := strings.ToLower(strings.TrimPrefix(topic, "0x"))
	if len(t) > 40 {
		t = t[len(t)-40:]
	}
	return "0x" + t
}
