// Package indexer 链事件索引服务（公共底座核心）：
//   - 区块区间轮询 + 断点续跑（t_chain_sync_point）
//   - 事件标准化落库 + tx_hash/log_index 全局幂等
//   - 链分叉/区块回滚检测 → 冲红回退 + 回滚工单
//   - 事件按合约/方向分发至业务模块（充值/结算/Mint/Burn）
package indexer

import (
	"context"
	"encoding/hex"
	"fmt"
	"log"
	"math/big"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"web3-asset-platform/internal/chain"
	"web3-asset-platform/internal/config"
	"web3-asset-platform/internal/gateway"
	"web3-asset-platform/internal/model"
	"web3-asset-platform/internal/pkg/e"
	"web3-asset-platform/internal/pkg/notify"
	"web3-asset-platform/internal/pkg/resilience"
	"web3-asset-platform/internal/pkg/u"
	"web3-asset-platform/internal/service"
)

// ContractBinding 合约绑定：业务模块向索引器注册的事件处理声明（可插拔扩展点）
type ContractBinding struct {
	Decimals   int32     // ERC20 精度（AsNFT=false 时用于金额换算）
	AsNFT      bool      // true: 事件 value 视为 tokenId（不做金额换算）
	Handler    func(lg chain.ChainLog, from, to string, value *big.Int) error // 新事件业务处理（nil=仅底座校验）
	Reactivate func(txHash string, logIndex, blockNumber int64) error          // 回滚事件重新打包激活（可空）
	OnRollback func(fromBlock int64) error                                    // 回滚区间业务冲红（可空）
}

// Indexer 链索引器
type Indexer struct {
	db       *gorm.DB
	client   chain.Client
	cfg      *config.Config
	gw       *gateway.Gateway
	wo       *service.WorkOrderService
	notifier notify.Notifier
	syncHook func(latest int64) error // 每轮同步完成钩子（如充值订单确认数推进），SetSyncHook 注入
	mu       sync.RWMutex
	bindings map[string]ContractBinding // normalize(合约地址) → 绑定声明
}

// New 构造
func New(db *gorm.DB, client chain.Client, cfg *config.Config, gw *gateway.Gateway,
	wo *service.WorkOrderService, notifier notify.Notifier) *Indexer {
	if notifier == nil {
		notifier = notify.LoggerNotifier{}
	}
	return &Indexer{db: db, client: client, cfg: cfg, gw: gw, wo: wo,
		notifier: notifier, bindings: map[string]ContractBinding{}}
}

// Bind 注册合约绑定（业务接入点）：新业务无需修改索引器代码
func (i *Indexer) Bind(contract string, b ContractBinding) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.bindings[u.NormalizeAddress(contract)] = b
}

// SetSyncHook 注册每轮同步完成钩子（如充值订单确认数推进、对账等周期性联动）
func (i *Indexer) SetSyncHook(fn func(latest int64) error) { i.syncHook = fn }

// binding 查询合约绑定
func (i *Indexer) binding(addr string) (ContractBinding, bool) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	b, ok := i.bindings[u.NormalizeAddress(addr)]
	return b, ok
}

// contractList 已注册合约地址列表（同步/回滚遍历用）
func (i *Indexer) contractList() []string {
	i.mu.RLock()
	defer i.mu.RUnlock()
	out := make([]string, 0, len(i.bindings))
	for c := range i.bindings {
		out = append(out, c)
	}
	return out
}

// Run 启动轮询循环（goroutine 调用）
// RPC 不稳定容错：连续失败 5 次熔断，冷却 30s 后半开试探（防止节点故障时雪崩刷日志）
func (i *Indexer) Run(ctx context.Context) {
	interval := time.Duration(i.cfg.Chain.BlockPollSeconds) * time.Second
	cb := resilience.NewCircuit(5, 30*time.Second)
	log.Printf("[indexer] 启动区块同步循环 interval=%v chain=%s", interval, i.cfg.Chain.Driver)
	for {
		select {
		case <-ctx.Done():
			log.Printf("[indexer] 停止")
			return
		case <-time.After(interval):
			if !cb.Allow() {
				log.Printf("[indexer][熔断] 链节点持续异常，本轮跳过（状态=%s）", cb.State())
				continue
			}
			// 单轮 panic 隔离（如异常日志/脏数据触发）：恢复并记告警，绝不让索引 goroutine 崩掉整个进程
			syncErr := func() (err error) {
				defer func() {
					if r := recover(); r != nil {
						err = fmt.Errorf("panic: %v", r)
						log.Printf("[indexer][告警] 同步轮次 panic 已恢复: %v\n%s", r, debug.Stack())
					}
				}()
				return i.SyncOnce(ctx)
			}()
			cb.Record(syncErr == nil)
			if syncErr != nil {
				log.Printf("[indexer][告警] 同步异常(连续%d次): %v", cb.Fails(), syncErr)
			}
		}
	}
}

// SyncOnce 单轮同步：回滚检测 → 批量拉取事件 → 分发处理 → 推进确认数/状态机
func (i *Indexer) SyncOnce(ctx context.Context) error {
	latest, err := i.client.BlockNumber(ctx)
	if err != nil {
		return e.New(e.CodeChainError, "获取最新区块失败: "+err.Error())
	}

	// 1. 链重组/回滚检测（以已入库事件所在区块哈希为准；模拟链可经 reorg_check=false 关闭）
	rollbackFrom := int64(0)
	if i.cfg.Chain.ReorgCheck == nil || *i.cfg.Chain.ReorgCheck {
		var err error
		rollbackFrom, err = i.detectReorg(ctx)
		if err != nil {
			return err
		}
	}
	if rollbackFrom > 0 {
		log.Printf("[indexer][告警] 检测到区块回滚: fromBlock=%d latest=%d", rollbackFrom, latest)
		if err := i.handleRollback(rollbackFrom); err != nil {
			return fmt.Errorf("处理区块回滚失败: %w", err)
		}
	}

	// 2. 各绑定合约区间事件同步（断点续跑；合约清单来自注册表）
	for _, contract := range i.contractList() {
		if err := i.syncContract(ctx, contract, latest); err != nil {
			return err
		}
	}

	// 3. 同步完成钩子（默认：充值订单确认数推进，达标记账入账）
	if i.syncHook != nil {
		if err := i.syncHook(int64(latest)); err != nil {
			log.Printf("[indexer][告警] 同步钩子异常: %v", err)
		}
	}

	// 4. 交易网关状态机推进（BROADCASTED→CONFIRMED→FINAL / FAILED）
	if err := i.gw.SyncStatus(ctx, latest); err != nil {
		log.Printf("[indexer][告警] 网关状态推进异常: %v", err)
	}
	return nil
}

// detectReorg 检测最近回滚窗口内已入库事件的区块哈希是否与当前链一致
// 返回受影响的最小区块高度（0=无回滚）
func (i *Indexer) detectReorg(ctx context.Context) (int64, error) {
	window := int64(i.cfg.Chain.FinalThreshold + 5)
	var events []model.ChainEventRaw
	err := i.db.Where("status IN ?", []string{model.EventStatusProcessed, model.EventStatusDiscarded}).
		Order("block_number DESC").Limit(50).Find(&events).Error
	if err != nil || len(events) == 0 {
		return 0, err
	}
	minAffected := int64(0)
	for _, ev := range events {
		if minAffected > 0 && ev.BlockNumber < minAffected-window {
			break
		}
		header, err := i.client.HeaderByNumber(ctx, uint64(ev.BlockNumber))
		if err != nil || header == nil || header.Hash == "" {
			continue // 节点暂不可查/该高度不可得，跳过
		}
		if !strings.EqualFold(header.Hash, ev.BlockHash) {
			// 二次确认：排除节点瞬时竞态（如刚打包块的RPC视图短暂不一致），两次均不一致才判定回滚
			header, err = i.client.HeaderByNumber(ctx, uint64(ev.BlockNumber))
			if err != nil || header == nil || header.Hash == "" || strings.EqualFold(header.Hash, ev.BlockHash) {
				continue
			}
			log.Printf("[indexer] 区块哈希不一致 height=%d old=%s new=%s", ev.BlockNumber, ev.BlockHash, header.Hash)
			if minAffected == 0 || ev.BlockNumber < minAffected {
				minAffected = ev.BlockNumber
			}
		}
	}
	return minAffected, nil
}

// handleRollback 处理回滚：事件标记ROLLBACK → 重置各绑定合约同步位点 → 业务冲红回调 → 汇总工单+告警
func (i *Indexer) handleRollback(fromBlock int64) error {
	// 事务内：事件标记 + 同步位点重置
	err := i.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.ChainEventRaw{}).
			Where("block_number >= ? AND status = ?", fromBlock, model.EventStatusProcessed).
			Update("status", model.EventStatusRollback).Error; err != nil {
			return err
		}
		for _, c := range i.contractList() {
			if err := tx.Model(&model.ChainSyncPoint{}).
				Where("chain_id = ? AND contract_address = ?", i.cfg.Chain.ChainID, c).
				Updates(map[string]interface{}{"last_synced_block": fromBlock - 1, "update_time": gorm.Expr("now()")}).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	// 各绑定业务的回滚冲红回调（事务外执行避免长事务）
	for _, c := range i.contractList() {
		if b, ok := i.binding(c); ok && b.OnRollback != nil {
			if err := b.OnRollback(fromBlock); err != nil {
				log.Printf("[indexer][告警] 合约 %s 回滚回调异常: %v", c, err)
			}
		}
	}
	// 汇总回滚工单 + 告警外发
	_, _ = i.wo.Create(0, service.CreateParam{
		WorkType:    model.WorkTypeBlockRollback,
		BizType:     "CHAIN",
		Description: fmt.Sprintf("检测到链分叉回滚 fromBlock=%d，已自动冲红受影响流水并回退余额，请复核", fromBlock),
	})
	i.notifier.Notify("区块回滚告警",
		fmt.Sprintf("检测到链分叉回滚 fromBlock=%d，受影响充值单已自动冲红回退并生成工单，请人工复核", fromBlock))
	return nil
}

// topic0 取事件签名：匿名事件（无 topics）返回空串，落库后由 ParseTransfer 判定 Discarded
func topic0(topics []string) string {
	if len(topics) == 0 {
		return ""
	}
	return topics[0]
}

// syncContract 同步单合约事件区间
func (i *Indexer) syncContract(ctx context.Context, contract string, latest uint64) error {
	addr := u.NormalizeAddress(contract)
	var sp model.ChainSyncPoint
	err := i.db.Where("chain_id = ? AND contract_address = ?", i.cfg.Chain.ChainID, addr).First(&sp).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			// 新建位点置 -1：下一轮从创世块 0 起扫（Hardhat 等链首笔部署/铸造交易即块0，跳过会漏事件）
			sp = model.ChainSyncPoint{ChainID: i.cfg.Chain.ChainID, ContractAddress: addr, LastSyncedBlock: -1}
			if err := i.db.Create(&sp).Error; err != nil {
				return err
			}
		} else {
			return err
		}
	}
	fromI := sp.LastSyncedBlock + 1
	if fromI < 0 {
		fromI = 0
	}
	from := uint64(fromI)
	if from > latest {
		return nil
	}
	to := latest
	if to-from > i.cfg.Chain.SyncBatchBlocks-1 {
		to = from + i.cfg.Chain.SyncBatchBlocks - 1
	}
	logs, err := i.client.FilterLogs(ctx, from, to, addr)
	if err != nil {
		return e.New(e.CodeChainError, "拉取区块日志失败: "+err.Error())
	}
	for _, lg := range logs {
		if perr := i.processLog(lg); perr != nil {
			log.Printf("[indexer][告警] 事件处理异常 tx=%s: %v", lg.TxHash, perr)
		}
	}
	// 推进同步位点
	if err := i.db.Model(&model.ChainSyncPoint{}).Where("id = ?", sp.ID).
		Update("last_synced_block", int64(to)).Error; err != nil {
		return err
	}
	return nil
}

// processLog 单事件处理：幂等落库 → 绑定表分发（业务注册制，底座不改码）
func (i *Indexer) processLog(lg chain.ChainLog) error {
	// 幂等落库（tx_hash+log_index 唯一约束）
	created, err := i.persistEvent(lg)
	if err != nil {
		return err
	}
	if !created {
		return nil // 重复推送：直接丢弃，绝不重复记账
	}
	from, to, value, ok := chain.ParseTransfer(lg.Topics, lg.Data)
	if !ok {
		i.markEventStatus(lg, model.EventStatusDiscarded)
		return nil
	}
	// 未绑定合约：丢弃（新业务通过 Bind 注册，无需修改索引器）
	b, bound := i.binding(lg.Address)
	if !bound {
		i.markEventStatus(lg, model.EventStatusDiscarded)
		return nil
	}
	// 底座通用校验：广播交易事件一致性（金额/tokenId与业务单据比对，异常落FUND_DIFF工单）
	amount := decimal.Zero
	var tokenID *big.Int
	if b.AsNFT {
		tokenID = value
	} else {
		amount = decimal.NewFromBigInt(value, -b.Decimals)
	}
	if verr := i.verifyBroadcastEvent(lg.TxHash, from, to, amount, tokenID); verr != nil {
		log.Printf("[indexer][告警] 广播事件校验异常 tx=%s: %v", lg.TxHash, verr)
	}
	// 业务事件处理（充值入账等，由业务注册的 Handler 决定）
	if b.Handler != nil {
		if herr := b.Handler(lg, from, to, value); herr != nil {
			return herr
		}
	}
	i.markEventStatus(lg, model.EventStatusProcessed)
	return nil
}

// persistEvent 幂等落库：重复事件返回 created=false；
// 回滚后重新出现（reorg re-include）的事件重新置为PENDING允许再次处理
func (i *Indexer) persistEvent(lg chain.ChainLog) (bool, error) {
	var b strings.Builder
	b.WriteString("topics=")
	b.WriteString(strings.Join(lg.Topics, ","))
	b.WriteString(";data=0x")
	b.WriteString(hex.EncodeToString(lg.Data))
	ev := model.ChainEventRaw{
		ChainID:         i.cfg.Chain.ChainID,
		BlockNumber:     int64(lg.BlockNumber),
		BlockHash:       lg.BlockHash,
		TxHash:          lg.TxHash,
		LogIndex:        int64(lg.LogIndex),
		ContractAddress: lg.Address,
		Topic0:          topic0(lg.Topics), // 匿名事件 topics 为空，不可直接下标
		EventData:       b.String(),
		Status:          model.EventStatusPending,
	}
	res := i.db.Clauses(clause.OnConflict{DoNothing: true}).Create(&ev)
	if res.Error != nil {
		return false, res.Error
	}
	if res.RowsAffected == 0 {
		// 已存在：若为回滚态则重新激活（reorg后交易重新打包）
		var exist model.ChainEventRaw
		if err := i.db.Where("tx_hash = ? AND log_index = ?", lg.TxHash, lg.LogIndex).First(&exist).Error; err == nil {
			if exist.Status == model.EventStatusRollback {
				i.db.Model(&model.ChainEventRaw{}).Where("id = ?", exist.ID).
					Updates(map[string]interface{}{"status": model.EventStatusPending, "block_hash": lg.BlockHash, "block_number": int64(lg.BlockNumber)})
				// 业务侧重新激活回调（充值单 ROLLBACK→WAIT_CONFIRM 等）
				if b, ok := i.binding(exist.ContractAddress); ok && b.Reactivate != nil {
					if rerr := b.Reactivate(lg.TxHash, int64(lg.LogIndex), int64(lg.BlockNumber)); rerr != nil {
						log.Printf("[indexer][告警] 事件重新激活回调异常 tx=%s: %v", lg.TxHash, rerr)
					}
				}
				return true, nil // 返回true：本轮继续走下方分派逻辑重新处理（Handler内幂等兜底）
			}
		}
		return false, nil
	}
	return true, nil
}

// verifyBroadcastEvent 广播交易事件一致性校验（异常场景4：链上金额和业务单据金额不匹配）
//   - usdc事件：校验收款地址与金额
//   - nft事件：校验 tokenId
//   不匹配：拒绝入账语义 → 生成资金差异工单（不自动调账）
func (i *Indexer) verifyBroadcastEvent(txHash, from, to string, amount decimal.Decimal, tokenID *big.Int) error {
	btx, err := i.gw.FindByTxHash(txHash)
	if err != nil {
		return nil // 非本平台广播交易（如外部用户互转），无需校验
	}
	mismatch := ""
	switch btx.BizType {
	case model.BizTypeWithdraw:
		var order model.WithdrawOrder
		if err := i.db.First(&order, "id = ?", btx.BizID).Error; err != nil {
			return err
		}
		if order.TargetAddress != to || !order.Amount.Equal(amount) {
			mismatch = fmt.Sprintf("提现单#%d 期望 to=%s amount=%s 实际 to=%s amount=%s",
				order.ID, order.TargetAddress, order.Amount.String(), to, amount.String())
		}
	case model.BizTypeStableTransfer:
		var order model.StablecoinSettleOrder
		if err := i.db.First(&order, "id = ?", btx.BizID).Error; err != nil {
			return err
		}
		if order.ReceiverAddress != to || !order.Amount.Equal(amount) {
			mismatch = fmt.Sprintf("结算单#%d 期望 to=%s amount=%s 实际 to=%s amount=%s",
				order.ID, order.ReceiverAddress, order.Amount.String(), to, amount.String())
		}
	case model.BizTypeRwaMint:
		var issue model.RwaTokenIssue
		if err := i.db.First(&issue, "id = ?", btx.BizID).Error; err != nil {
			return err
		}
		if issue.ReceiverAddress != to || issue.TokenID.BigInt().Cmp(tokenID) != 0 {
			mismatch = fmt.Sprintf("发行单#%d 期望 to=%s tokenId=%s 实际 to=%s tokenId=%s",
				issue.ID, issue.ReceiverAddress, issue.TokenID.String(), to, tokenID.String())
		}
	case model.BizTypeRwaBurn:
		var apply model.RwaRedeemApply
		if err := i.db.First(&apply, "id = ?", btx.BizID).Error; err != nil {
			return err
		}
		if apply.TokenID.BigInt().Cmp(tokenID) != 0 {
			mismatch = fmt.Sprintf("赎回单#%d 期望 tokenId=%s 实际 tokenId=%s",
				apply.ID, apply.TokenID.String(), tokenID.String())
		}
	}
	if mismatch != "" {
		_, _ = i.wo.Create(0, service.CreateParam{
			WorkType:    model.WorkTypeFundDiff,
			BizType:     btx.BizType,
			BizID:       btx.BizID,
			Description: "链上事件与业务单据不一致，拒绝按原单据语义入账: " + mismatch,
		})
	}
	return nil
}

// markEventStatus 更新事件处理状态（事件表状态为处理标记，允许变更）
func (i *Indexer) markEventStatus(lg chain.ChainLog, status string) {
	i.db.Model(&model.ChainEventRaw{}).
		Where("tx_hash = ? AND log_index = ?", lg.TxHash, lg.LogIndex).
		Update("status", status)
}
