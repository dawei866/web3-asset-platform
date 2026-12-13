// Package chain is the unified abstraction layer for chain interaction.
// It hides concrete chain implementations from upper layers (indexer/transaction gateway/reconciliation center):
//   - MockChain: built-in in-memory mock chain (local development/testing/demo, no real node required)
//   - EthClient: real RPC implementation via go-ethereum (public chains such as Sepolia)
package chain

import (
	"context"
	"encoding/hex"
	"math/big"
	"strings"
)

// Event and address constants
const (
	// Topic0Transfer is the ERC20/ERC721 Transfer event signature (both share the same topic0)
	Topic0Transfer = "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"
	// AddressZero is the zero address (mint source / burn destination)
	AddressZero = "0x0000000000000000000000000000000000000000"
)

// ChainLog is the unified chain event log structure.
type ChainLog struct {
	BlockNumber uint64
	BlockHash   string
	TxHash      string
	LogIndex    uint
	Address     string   // contract address emitting the event (lowercase)
	Topics      []string // topic0=signature, topic1=from, topic2=to
	Data        []byte   // ERC20=amount; ERC721=tokenId
}

// BlockHeader is a block header (used for chain reorg detection).
type BlockHeader struct {
	Number uint64
	Hash   string
}

// TxReceipt is a transaction receipt.
type TxReceipt struct {
	TxHash      string
	BlockNumber uint64
	BlockHash   string
	Status      uint64 // 1=success 0=failed
}

// Client is the unified chain client interface.
type Client interface {
	// Basic queries
	ChainID(ctx context.Context) (int64, error)
	BlockNumber(ctx context.Context) (uint64, error)                         // latest block height
	HeaderByNumber(ctx context.Context, number uint64) (*BlockHeader, error) // block header at a given height
	FilterLogs(ctx context.Context, fromBlock, toBlock uint64, address string) ([]ChainLog, error)
	// filter logs in a block range by contract address
	TxReceipt(ctx context.Context, txHash string) (*TxReceipt, bool, error) // found=false means not yet mined

	// Balances and supply (used by the reconciliation center)
	ERC20BalanceOf(ctx context.Context, contract, address string) (*big.Int, error)
	NFTTotalSupply(ctx context.Context, contract string) (*big.Int, error)
	NFTOwnerOf(ctx context.Context, contract string, tokenID *big.Int) (string, error) // verify on-chain certificate ownership at redemption

	// Transaction submission (used by the transaction gateway), returns the transaction hash
	SubmitERC20Transfer(ctx context.Context, from, to, contract string, amount *big.Int) (string, error)
	SubmitMintNFT(ctx context.Context, contract, to string, tokenID *big.Int) (string, error)
	SubmitBurnNFT(ctx context.Context, contract string, tokenID *big.Int) (string, error)
}

// MockController is the control interface specific to the mock chain (non-nil only under the mock driver).
type MockController interface {
	// SimulateDeposit simulates a user deposit into the platform hot wallet (passive deposit event source)
	SimulateDeposit(from, to, contract string, amount *big.Int) (string, error)
	// RequestReorg simulates a chain fork/reorg: discards the latest depth blocks and mines equal-height replacement blocks
	RequestReorg(depth int)
	// FailNextTx makes the next submitted transaction fail on-chain (for testing failure scenarios)
	FailNextTx()
	// ForceAdvanceBlocks force-appends n empty blocks (test helper: advance confirmations)
	ForceAdvanceBlocks(n int)
}

// ParseTransfer parses a Transfer event, compatible with both standards:
//   - ERC20 style: topics[1]=from, topics[2]=to, value encoded in data
//   - ERC721 style: topics[3]=tokenId (indexed), data empty
func ParseTransfer(topics []string, data []byte) (from, to string, value *big.Int, ok bool) {
	if len(topics) < 3 {
		return "", "", nil, false
	}
	from = TopicToAddress(topics[1])
	to = TopicToAddress(topics[2])
	if len(topics) >= 4 {
		value = new(big.Int).SetBytes(hexToBytes(topics[3])) // ERC721: tokenId is the third indexed parameter
	} else {
		value = new(big.Int).SetBytes(data) // ERC20: value in data
	}
	return from, to, value, true
}

// hexToBytes converts a 0x hex string to bytes (returns an empty slice on error, value falls to 0)
func hexToBytes(h string) []byte {
	b, err := hex.DecodeString(strings.TrimPrefix(strings.ToLower(h), "0x"))
	if err != nil {
		return nil
	}
	return b
}

// TopicToAddress restores a topic into a 0x address (lowercase, last 40 hex chars, tolerant of any padding length)
func TopicToAddress(topic string) string {
	t := strings.ToLower(strings.TrimPrefix(topic, "0x"))
	if len(t) > 40 {
		t = t[len(t)-40:]
	}
	return "0x" + t
}
