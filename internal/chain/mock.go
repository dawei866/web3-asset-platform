package chain

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"
)

// MockChain is an in-memory mock chain:
//   - a mined block is immediately confirmed (simulated chain finalizes instantly), block hashes are stable;
//   - supports SimulateDeposit to simulate user deposits, RequestReorg to simulate chain fork/reorg,
//     and FailNextTx to simulate on-chain failures;
//   - automatically appends empty blocks at the configured interval, driving the "confirmation count" upward.
type MockChain struct {
	mu       sync.Mutex
	chainID  int64
	blocks   []*mockBlock                   // blocks[i].number = i+1
	erc20    map[string]map[string]*big.Int // contract -> addr -> raw balance
	nft      map[string]*mockNft            // contract -> nft state
	txs      map[string]*mockTx             // txHash -> tx
	nextNFT  map[string]*big.Int            // contract -> auto token id
	reorgCnt int
	autoMine time.Duration
	lastMine time.Time
	failNext bool
	decimals int32
}

type mockBlock struct {
	number   uint64
	hash     string
	txHashes []string
	logs     []ChainLog
}

type mockNft struct {
	owners map[string]string // tokenID -> owner
	supply *big.Int
}

type mockTx struct {
	txHash      string
	blockNumber uint64
	status      uint64
	logs        []ChainLog
}

// NewMockChain creates the mock chain; when autoMine<=0 no empty blocks are mined (deterministic unit tests).
func NewMockChain(chainID int64, autoMine time.Duration, decimals int32) *MockChain {
	m := &MockChain{
		chainID:  chainID,
		erc20:    map[string]map[string]*big.Int{},
		nft:      map[string]*mockNft{},
		txs:      map[string]*mockTx{},
		nextNFT:  map[string]*big.Int{},
		autoMine: autoMine,
		lastMine: time.Now(),
		decimals: decimals,
	}
	// genesis block (height 1)
	m.mineEmpty()
	return m
}

// ---- Client interface implementation ----

func (m *MockChain) ChainID(ctx context.Context) (int64, error) { return m.chainID, nil }

func (m *MockChain) BlockNumber(ctx context.Context) (uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	// the mock chain mines empty blocks automatically at intervals to advance confirmations
	if m.autoMine > 0 && time.Since(m.lastMine) >= m.autoMine {
		m.mineEmpty()
		m.lastMine = time.Now()
	}
	return uint64(len(m.blocks)), nil
}

func (m *MockChain) HeaderByNumber(ctx context.Context, number uint64) (*BlockHeader, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if number == 0 || number > uint64(len(m.blocks)) {
		return nil, fmt.Errorf("mock chain: block %d not found", number)
	}
	b := m.blocks[number-1]
	return &BlockHeader{Number: b.number, Hash: b.hash}, nil
}

func (m *MockChain) FilterLogs(ctx context.Context, fromBlock, toBlock uint64, address string) ([]ChainLog, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	addr := strings.ToLower(address)
	var out []ChainLog
	for _, b := range m.blocks {
		if b.number < fromBlock || b.number > toBlock {
			continue
		}
		for _, l := range b.logs {
			if l.Address == addr {
				out = append(out, l)
			}
		}
	}
	return out, nil
}

func (m *MockChain) TxReceipt(ctx context.Context, txHash string) (*TxReceipt, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.txs[txHash]
	if !ok {
		return nil, false, nil
	}
	blk := m.blocks[t.blockNumber-1]
	return &TxReceipt{
		TxHash:      t.txHash,
		BlockNumber: t.blockNumber,
		BlockHash:   blk.hash,
		Status:      t.status,
	}, true, nil
}

func (m *MockChain) ERC20BalanceOf(ctx context.Context, contract, address string) (*big.Int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := strings.ToLower(contract)
	balances := m.erc20[c]
	if balances == nil {
		return big.NewInt(0), nil
	}
	v, ok := balances[strings.ToLower(address)]
	if !ok {
		return big.NewInt(0), nil
	}
	return new(big.Int).Set(v), nil
}

func (m *MockChain) NFTTotalSupply(ctx context.Context, contract string) (*big.Int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.nft[strings.ToLower(contract)]
	if st == nil {
		return big.NewInt(0), nil
	}
	return new(big.Int).Set(st.supply), nil
}

func (m *MockChain) NFTOwnerOf(ctx context.Context, contract string, tokenID *big.Int) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.nft[strings.ToLower(contract)]
	if st == nil || st.owners[tokenID.String()] == "" {
		return AddressZero, fmt.Errorf("mock chain: token %s not exists", tokenID.String())
	}
	return st.owners[tokenID.String()], nil
}

func (m *MockChain) SubmitERC20Transfer(ctx context.Context, from, to, contract string, amount *big.Int) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failNext {
		m.failNext = false
		return "", fmt.Errorf("mock chain: out of gas (simulated on-chain failure)")
	}
	c := strings.ToLower(contract)
	fromB, toB := strings.ToLower(from), strings.ToLower(to)
	// simulated balance check (same semantics as a real chain: fails when balance is insufficient)
	bal := m.erc20[c][fromB]
	if bal == nil || bal.Cmp(amount) < 0 {
		return "", fmt.Errorf("mock chain: insufficient balance of %s", fromB)
	}
	m.erc20[c][fromB] = new(big.Int).Sub(bal, amount)
	cur := m.erc20[c][toB]
	if cur == nil {
		cur = big.NewInt(0)
	}
	m.erc20[c][toB] = new(big.Int).Add(cur, amount)

	log := m.newTransferLog(c, fromB, toB, amount)
	tx := m.mineTx([]ChainLog{log})
	return tx, nil
}

func (m *MockChain) SubmitMintNFT(ctx context.Context, contract, to string, tokenID *big.Int) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failNext {
		m.failNext = false
		return "", fmt.Errorf("mock chain: mint reverted (simulated on-chain failure)")
	}
	c := strings.ToLower(contract)
	st := m.nft[c]
	if st == nil {
		st = &mockNft{owners: map[string]string{}, supply: big.NewInt(0)}
		m.nft[c] = st
	}
	id := tokenID.String()
	if _, exists := st.owners[id]; exists {
		return "", fmt.Errorf("mock chain: token %s already exists", id)
	}
	st.owners[id] = strings.ToLower(to)
	st.supply = new(big.Int).Add(st.supply, big.NewInt(1))

	log := m.newNftTransferLog(c, AddressZero, strings.ToLower(to), tokenID)
	tx := m.mineTx([]ChainLog{log})
	return tx, nil
}

func (m *MockChain) SubmitBurnNFT(ctx context.Context, contract string, tokenID *big.Int) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failNext {
		m.failNext = false
		return "", fmt.Errorf("mock chain: burn reverted (simulated on-chain failure)")
	}
	c := strings.ToLower(contract)
	st := m.nft[c]
	id := tokenID.String()
	if st == nil || st.owners[id] == "" {
		return "", fmt.Errorf("mock chain: token %s not exists", id)
	}
	owner := st.owners[id]
	delete(st.owners, id)
	st.supply = new(big.Int).Sub(st.supply, big.NewInt(1))

	log := m.newNftTransferLog(c, owner, AddressZero, tokenID)
	tx := m.mineTx([]ChainLog{log})
	return tx, nil
}

// ---- MockController interface implementation ----

// SimulateDeposit simulates a user deposit: user external address -> platform hot wallet (external address balance is unrestricted)
func (m *MockChain) SimulateDeposit(from, to, contract string, amount *big.Int) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := strings.ToLower(contract)
	log := m.newTransferLog(c, strings.ToLower(from), strings.ToLower(to), amount)
	return m.mineTx([]ChainLog{log}), nil
}

// RequestReorg simulates a chain fork/reorg: discards the latest depth blocks (their transactions/events become invalid) and mines equal-height replacement blocks
func (m *MockChain) RequestReorg(depth int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := len(m.blocks)
	if depth >= n {
		depth = n - 1
	}
	if depth <= 0 {
		return
	}
	// transactions in the reverted blocks disappear from the chain (receipt lookup fails)
	for _, b := range m.blocks[n-depth:] {
		for _, h := range b.txHashes {
			delete(m.txs, h)
		}
	}
	// undo the on-chain effects of mint/burn/transfer within that range
	for _, b := range m.blocks[n-depth:] {
		m.revertChainState(b)
	}
	m.blocks = m.blocks[:n-depth]
	m.reorgCnt++
	for i := 0; i < depth; i++ {
		m.mineEmpty()
	}
	m.lastMine = time.Now()
}

// FailNextTx makes the next Submit* transaction fail on-chain.
func (m *MockChain) FailNextTx() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failNext = true
}

// ForceAdvanceBlocks force-appends n empty blocks (test helper: advance confirmations).
func (m *MockChain) ForceAdvanceBlocks(n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := 0; i < n; i++ {
		m.mineEmpty()
	}
	m.lastMine = time.Now()
}

// SeedBalance initializes an account's on-chain balance (used by seed data/tests).
func (m *MockChain) SeedBalance(contract, address string, amount *big.Int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := strings.ToLower(contract)
	if m.erc20[c] == nil {
		m.erc20[c] = map[string]*big.Int{}
	}
	m.erc20[c][strings.ToLower(address)] = new(big.Int).Set(amount)
}

// ---- internal methods (callers must hold the lock) ----

func (m *MockChain) mineEmpty() {
	n := uint64(len(m.blocks) + 1)
	m.blocks = append(m.blocks, &mockBlock{
		number: n,
		hash:   m.genHash(n),
	})
}

// mineTx packs a transaction together with its logs into a new block
func (m *MockChain) mineTx(logs []ChainLog) string {
	n := uint64(len(m.blocks) + 1)
	txHash := m.genTxHash()
	blockHash := m.genHash(n)
	for i := range logs {
		logs[i].BlockNumber = n
		logs[i].BlockHash = blockHash
		logs[i].TxHash = txHash
	}
	blk := &mockBlock{number: n, hash: blockHash, txHashes: []string{txHash}, logs: logs}
	m.blocks = append(m.blocks, blk)
	m.txs[txHash] = &mockTx{txHash: txHash, blockNumber: n, status: 1}
	return txHash
}

// revertChainState reverts the state changes produced by transactions in one block (NFT mint/burn, ERC20 transfers)
func (m *MockChain) revertChainState(b *mockBlock) {
	for _, l := range b.logs {
		if len(l.Topics) < 3 || l.Topics[0] != Topic0Transfer {
			continue
		}
		from := topicToAddress(l.Topics[1])
		to := topicToAddress(l.Topics[2])
		raw := new(big.Int).SetBytes(l.Data)
		// NFT contract: undo mint/burn
		if st, ok := m.nft[l.Address]; ok {
			id := raw.String()
			if from == AddressZero { // mint → undo
				delete(st.owners, id)
				st.supply = new(big.Int).Sub(st.supply, big.NewInt(1))
			} else if to == AddressZero { // burn → restore
				st.owners[id] = from
				st.supply = new(big.Int).Add(st.supply, big.NewInt(1))
			}
			continue
		}
		// ERC20: restore balances in reverse
		if m.erc20[l.Address] != nil {
			if cur, ok := m.erc20[l.Address][to]; ok && cur.Cmp(raw) >= 0 {
				m.erc20[l.Address][to] = new(big.Int).Sub(cur, raw)
			}
			if cur, ok := m.erc20[l.Address][from]; ok {
				m.erc20[l.Address][from] = new(big.Int).Add(cur, raw)
			}
		}
	}
}

func (m *MockChain) newTransferLog(contract, from, to string, amount *big.Int) ChainLog {
	n := uint64(len(m.blocks) + 1)
	return ChainLog{
		BlockNumber: n,
		BlockHash:   "", // filled by mineTx
		TxHash:      "", // filled by mineTx
		LogIndex:    0,
		Address:     contract,
		Topics:      []string{Topic0Transfer, addressToTopic(from), addressToTopic(to)},
		Data:        padBytes(amount.Bytes()),
	}
}

func (m *MockChain) newNftTransferLog(contract, from, to string, tokenID *big.Int) ChainLog {
	l := m.newTransferLog(contract, from, to, tokenID)
	return l
}

func (m *MockChain) genHash(n uint64) string {
	r := make([]byte, 4)
	_, _ = rand.Read(r)
	// 0x + 56-char height hex + 8-char random hex = exactly 66 chars (matches the on-chain 32-byte hash format)
	return fmt.Sprintf("0x%056x%s", n+uint64(m.reorgCnt), hex.EncodeToString(r))
}

func (m *MockChain) genTxHash() string {
	r := make([]byte, 32)
	_, _ = rand.Read(r)
	return "0x" + hex.EncodeToString(r)
}

// ---- helper functions ----

// addressToTopic pads an address into a 32-byte topic (0x + leading zeros to exactly 64 hex chars)
func addressToTopic(addr string) string {
	a := strings.ToLower(strings.TrimPrefix(addr, "0x"))
	if len(a) > 64 {
		a = a[len(a)-64:]
	}
	return "0x" + strings.Repeat("0", 64-len(a)) + a
}

// topicToAddress restores an address from a topic (delegates to the exported implementation, keeping parsing consistent with the indexer)
func topicToAddress(topic string) string {
	return TopicToAddress(topic)
}

// padBytes left-pads to 32 bytes (mimics solidity uint256 data encoding)
func padBytes(b []byte) []byte {
	out := make([]byte, 32)
	copy(out[32-len(b):], b)
	return out
}
