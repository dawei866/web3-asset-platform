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

// MockChain 内存模拟链：
//   - 出块即确认（模拟链立即打包），区块哈希稳定；
//   - 支持 SimulateDeposit 模拟用户充值、RequestReorg 模拟链分叉回滚、FailNextTx 模拟链上失败；
//   - 按配置间隔自动追加空块，驱动「区块确认数」不断增长。
type MockChain struct {
	mu       sync.Mutex
	chainID  int64
	blocks   []*mockBlock // blocks[i].number = i+1
	erc20    map[string]map[string]*big.Int            // contract -> addr -> raw balance
	nft      map[string]*mockNft                        // contract -> nft state
	txs      map[string]*mockTx                         // txHash -> tx
	nextNFT  map[string]*big.Int                        // contract -> auto token id
	reorgCnt int
	autoMine time.Duration
	lastMine time.Time
	failNext bool
	decimals int32
}

type mockBlock struct {
	number  uint64
	hash    string
	txHashes []string
	logs    []ChainLog
}

type mockNft struct {
	owners map[string]string // tokenID -> owner
	supply *big.Int
}

type mockTx struct {
	txHash       string
	blockNumber  uint64
	status       uint64
	logs         []ChainLog
}

// NewMockChain 创建模拟链，autoMine<=0 时不出空块（单测确定性）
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
	// 创世区块（高度1）
	m.mineEmpty()
	return m
}

// ---- Client 接口实现 ----

func (m *MockChain) ChainID(ctx context.Context) (int64, error) { return m.chainID, nil }

func (m *MockChain) BlockNumber(ctx context.Context) (uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	// 模拟链按间隔自动出空块，推进确认数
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
		return "", fmt.Errorf("mock chain: out of gas (模拟链上执行失败)")
	}
	c := strings.ToLower(contract)
	fromB, toB := strings.ToLower(from), strings.ToLower(to)
	// 模拟链余额检查（与真实链语义一致：余额不足则失败）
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
		return "", fmt.Errorf("mock chain: mint reverted (模拟链上执行失败)")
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
		return "", fmt.Errorf("mock chain: burn reverted (模拟链上执行失败)")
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

// ---- MockController 接口实现 ----

// SimulateDeposit 模拟用户充值：用户外部地址 -> 平台热钱包（外部地址余额不受限）
func (m *MockChain) SimulateDeposit(from, to, contract string, amount *big.Int) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := strings.ToLower(contract)
	log := m.newTransferLog(c, strings.ToLower(from), strings.ToLower(to), amount)
	return m.mineTx([]ChainLog{log}), nil
}

// RequestReorg 模拟链分叉回滚：丢弃最近 depth 个区块（其交易/事件随之失效），并重新出等高空块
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
	// 回滚区块中的交易从链上消失（回执查询不到）
	for _, b := range m.blocks[n-depth:] {
		for _, h := range b.txHashes {
			delete(m.txs, h)
		}
	}
	// 撤销该区间内 mint/burn/transfer 的链上状态效果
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

// FailNextTx 下一笔 Submit* 交易链上执行失败
func (m *MockChain) FailNextTx() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failNext = true
}

// ForceAdvanceBlocks 强制追加 n 个空块（测试辅助：推进确认数）
func (m *MockChain) ForceAdvanceBlocks(n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := 0; i < n; i++ {
		m.mineEmpty()
	}
	m.lastMine = time.Now()
}

// SeedBalance 初始化账户链上余额（种子数据/测试使用）
func (m *MockChain) SeedBalance(contract, address string, amount *big.Int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := strings.ToLower(contract)
	if m.erc20[c] == nil {
		m.erc20[c] = map[string]*big.Int{}
	}
	m.erc20[c][strings.ToLower(address)] = new(big.Int).Set(amount)
}

// ---- 内部方法（调用方需持有锁） ----

func (m *MockChain) mineEmpty() {
	n := uint64(len(m.blocks) + 1)
	m.blocks = append(m.blocks, &mockBlock{
		number: n,
		hash:   m.genHash(n),
	})
}

// mineTx 将一笔交易连同其日志打包进新区块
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

// revertChainState 回滚一个区块内交易产生的状态变化（NFT mint/burn、ERC20转账）
func (m *MockChain) revertChainState(b *mockBlock) {
	for _, l := range b.logs {
		if len(l.Topics) < 3 || l.Topics[0] != Topic0Transfer {
			continue
		}
		from := topicToAddress(l.Topics[1])
		to := topicToAddress(l.Topics[2])
		raw := new(big.Int).SetBytes(l.Data)
		// NFT 合约：撤销 mint/burn
		if st, ok := m.nft[l.Address]; ok {
			id := raw.String()
			if from == AddressZero { // mint → 撤销
				delete(st.owners, id)
				st.supply = new(big.Int).Sub(st.supply, big.NewInt(1))
			} else if to == AddressZero { // burn → 恢复
				st.owners[id] = from
				st.supply = new(big.Int).Add(st.supply, big.NewInt(1))
			}
			continue
		}
		// ERC20：反向恢复余额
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
		BlockHash:   "", // 由 mineTx 填充
		TxHash:      "", // 由 mineTx 填充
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
	// 0x + 56位高度hex + 8位随机hex = 恰好66字符（与链上32字节哈希格式一致）
	return fmt.Sprintf("0x%056x%s", n+uint64(m.reorgCnt), hex.EncodeToString(r))
}

func (m *MockChain) genTxHash() string {
	r := make([]byte, 32)
	_, _ = rand.Read(r)
	return "0x" + hex.EncodeToString(r)
}

// ---- 辅助函数 ----

// addressToTopic 地址补齐为 32 字节 topic（0x + 前导0至恰好64位hex）
func addressToTopic(addr string) string {
	a := strings.ToLower(strings.TrimPrefix(addr, "0x"))
	if len(a) > 64 {
		a = a[len(a)-64:]
	}
	return "0x" + strings.Repeat("0", 64-len(a)) + a
}

// topicToAddress topic 还原地址（委托导出实现，保证与索引器解析一致）
func topicToAddress(topic string) string {
	return TopicToAddress(topic)
}

// padBytes 左补齐32字节（模拟solidity uint256 data编码）
func padBytes(b []byte) []byte {
	out := make([]byte, 32)
	copy(out[32-len(b):], b)
	return out
}
