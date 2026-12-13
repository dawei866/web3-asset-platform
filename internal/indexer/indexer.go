// Package indexer is the chain event indexing service (core of the common base):
//   - block-range polling + resumable checkpoints (t_chain_sync_point)
//   - normalized event persistence with global idempotency on tx_hash/log_index
//   - chain fork/block reorg detection → reversal entries + rollback work orders
//   - events dispatched by contract/direction to business modules (deposit/settlement/Mint/Burn)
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

// ContractBinding is a contract binding: an event-handling declaration registered by business
// modules with the indexer (pluggable extension point).
type ContractBinding struct {
	Decimals   int32                                                          // ERC20 decimals (used for amount conversion when AsNFT=false)
	AsNFT      bool                                                           // true: the event value is treated as tokenId (no amount conversion)
	Handler    func(lg chain.ChainLog, from, to string, value *big.Int) error // new event business handling (nil=base validation only)
	Reactivate func(txHash string, logIndex, blockNumber int64) error         // reactivate events repackaged after rollback (optional)
	OnRollback func(fromBlock int64) error                                    // business reversal for the rollback range (optional)
}

// Indexer is the chain indexer.
type Indexer struct {
	db       *gorm.DB
	client   chain.Client
	cfg      *config.Config
	gw       *gateway.Gateway
	wo       *service.WorkOrderService
	notifier notify.Notifier
	syncHook func(latest int64) error // hook fired after each sync round (e.g. advancing deposit order confirmations), injected via SetSyncHook
	mu       sync.RWMutex
	bindings map[string]ContractBinding // normalize(contract address) → binding declaration
}

// New constructs an indexer.
func New(db *gorm.DB, client chain.Client, cfg *config.Config, gw *gateway.Gateway,
	wo *service.WorkOrderService, notifier notify.Notifier) *Indexer {
	if notifier == nil {
		notifier = notify.LoggerNotifier{}
	}
	return &Indexer{db: db, client: client, cfg: cfg, gw: gw, wo: wo,
		notifier: notifier, bindings: map[string]ContractBinding{}}
}

// Bind registers a contract binding (business integration point): new business modules need no indexer changes.
func (i *Indexer) Bind(contract string, b ContractBinding) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.bindings[u.NormalizeAddress(contract)] = b
}

// SetSyncHook registers the post-sync hook (e.g. deposit order confirmation advancement, reconciliation and other periodic triggers).
func (i *Indexer) SetSyncHook(fn func(latest int64) error) { i.syncHook = fn }

// binding looks up a contract binding.
func (i *Indexer) binding(addr string) (ContractBinding, bool) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	b, ok := i.bindings[u.NormalizeAddress(addr)]
	return b, ok
}

// contractList returns the registered contract addresses (used for sync/rollback traversal).
func (i *Indexer) contractList() []string {
	i.mu.RLock()
	defer i.mu.RUnlock()
	out := make([]string, 0, len(i.bindings))
	for c := range i.bindings {
		out = append(out, c)
	}
	return out
}

// Run starts the polling loop (invoked in a goroutine).
// Fault tolerance for unstable RPC: opens the circuit after 5 consecutive failures, half-open probe after a 30s cooldown
// (prevents log avalanches when a node goes down).
func (i *Indexer) Run(ctx context.Context) {
	interval := time.Duration(i.cfg.Chain.BlockPollSeconds) * time.Second
	cb := resilience.NewCircuit(5, 30*time.Second)
	log.Printf("[indexer] starting block sync loop interval=%v chain=%s", interval, i.cfg.Chain.Driver)
	for {
		select {
		case <-ctx.Done():
			log.Printf("[indexer] stopped")
			return
		case <-time.After(interval):
			if !cb.Allow() {
				log.Printf("[indexer][circuit-open] chain node persistently failing, skipping this round (state=%s)", cb.State())
				continue
			}
			// per-round panic isolation (e.g. triggered by abnormal logs/dirty data): recover and raise an alert,
			// never let the indexing goroutine crash the whole process
			syncErr := func() (err error) {
				defer func() {
					if r := recover(); r != nil {
						err = fmt.Errorf("panic: %v", r)
						log.Printf("[indexer][alert] sync round panic recovered: %v\n%s", r, debug.Stack())
					}
				}()
				return i.SyncOnce(ctx)
			}()
			cb.Record(syncErr == nil)
			if syncErr != nil {
				log.Printf("[indexer][alert] sync error (%d consecutive): %v", cb.Fails(), syncErr)
			}
		}
	}
}

// SyncOnce performs a single sync round: reorg detection → batch event fetch → dispatch handling → advance confirmations/state machine
func (i *Indexer) SyncOnce(ctx context.Context) error {
	latest, err := i.client.BlockNumber(ctx)
	if err != nil {
		return e.New(e.CodeChainError, "failed to fetch latest block: "+err.Error())
	}

	// 1. chain reorg/rollback detection (based on block hashes of persisted events; mock chains can disable via reorg_check=false)
	rollbackFrom := int64(0)
	if i.cfg.Chain.ReorgCheck == nil || *i.cfg.Chain.ReorgCheck {
		var err error
		rollbackFrom, err = i.detectReorg(ctx)
		if err != nil {
			return err
		}
	}
	if rollbackFrom > 0 {
		log.Printf("[indexer][alert] block rollback detected: fromBlock=%d latest=%d", rollbackFrom, latest)
		if err := i.handleRollback(rollbackFrom); err != nil {
			return fmt.Errorf("failed to handle block rollback: %w", err)
		}
	}

	// 2. sync events per bound contract within the range (resumable checkpoints; contract list from the registry)
	for _, contract := range i.contractList() {
		if err := i.syncContract(ctx, contract, latest); err != nil {
			return err
		}
	}

	// 3. post-sync hook (default: advance deposit order confirmations, credit when threshold reached)
	if i.syncHook != nil {
		if err := i.syncHook(int64(latest)); err != nil {
			log.Printf("[indexer][alert] sync hook error: %v", err)
		}
	}

	// 4. advance the transaction gateway state machine (BROADCASTED→CONFIRMED→FINAL / FAILED)
	if err := i.gw.SyncStatus(ctx, latest); err != nil {
		log.Printf("[indexer][alert] gateway state advancement error: %v", err)
	}
	return nil
}

// detectReorg checks whether the block hashes of persisted events within the recent rollback window match the current chain.
// Returns the smallest affected block height (0=no rollback).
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
			continue // node temporarily unavailable/height unavailable, skip
		}
		if !strings.EqualFold(header.Hash, ev.BlockHash) {
			// double check: rule out transient node races (e.g. briefly inconsistent RPC view of a freshly mined
			// block); only conclude rollback when both checks disagree
			header, err = i.client.HeaderByNumber(ctx, uint64(ev.BlockNumber))
			if err != nil || header == nil || header.Hash == "" || strings.EqualFold(header.Hash, ev.BlockHash) {
				continue
			}
			log.Printf("[indexer] block hash mismatch height=%d old=%s new=%s", ev.BlockNumber, ev.BlockHash, header.Hash)
			if minAffected == 0 || ev.BlockNumber < minAffected {
				minAffected = ev.BlockNumber
			}
		}
	}
	return minAffected, nil
}

// handleRollback handles a rollback: mark events ROLLBACK → reset sync points of bound contracts → business reversal callbacks → summary work order + alert
func (i *Indexer) handleRollback(fromBlock int64) error {
	// inside a transaction: event marking + sync point reset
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
	// reversal callbacks of bound business modules (executed outside the transaction to avoid long transactions)
	for _, c := range i.contractList() {
		if b, ok := i.binding(c); ok && b.OnRollback != nil {
			if err := b.OnRollback(fromBlock); err != nil {
				log.Printf("[indexer][alert] rollback callback error for contract %s: %v", c, err)
			}
		}
	}
	// summary rollback work order + alert delivery
	_, _ = i.wo.Create(0, service.CreateParam{
		WorkType:    model.WorkTypeBlockRollback,
		BizType:     "CHAIN",
		Description: fmt.Sprintf("Chain fork/reorg detected at fromBlock=%d; affected flows have been automatically reversed and balances rolled back, please review", fromBlock),
	})
	i.notifier.Notify("Block rollback alert",
		fmt.Sprintf("Chain fork/reorg detected at fromBlock=%d; affected deposit orders have been automatically reversed and a work order generated, manual review required", fromBlock))
	return nil
}

// topic0 returns the event signature: anonymous events (no topics) return an empty string;
// after persistence ParseTransfer will classify them as Discarded
func topic0(topics []string) string {
	if len(topics) == 0 {
		return ""
	}
	return topics[0]
}

// syncContract syncs the event range of a single contract
func (i *Indexer) syncContract(ctx context.Context, contract string, latest uint64) error {
	addr := u.NormalizeAddress(contract)
	var sp model.ChainSyncPoint
	err := i.db.Where("chain_id = ? AND contract_address = ?", i.cfg.Chain.ChainID, addr).First(&sp).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			// create the sync point at -1: next round starts from genesis block 0 (on Hardhat-like chains the
			// first deployment/mint transaction is at block 0; skipping it would miss events)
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
		return e.New(e.CodeChainError, "failed to fetch block logs: "+err.Error())
	}
	for _, lg := range logs {
		if perr := i.processLog(lg); perr != nil {
			log.Printf("[indexer][alert] event handling error tx=%s: %v", lg.TxHash, perr)
		}
	}
	// advance the sync point
	if err := i.db.Model(&model.ChainSyncPoint{}).Where("id = ?", sp.ID).
		Update("last_synced_block", int64(to)).Error; err != nil {
		return err
	}
	return nil
}

// processLog handles a single event: idempotent persistence → dispatch to bindings (business registration based, base code unchanged)
func (i *Indexer) processLog(lg chain.ChainLog) error {
	// idempotent persistence (tx_hash+log_index unique constraint)
	created, err := i.persistEvent(lg)
	if err != nil {
		return err
	}
	if !created {
		return nil // duplicate push: discard outright, never double-book
	}
	from, to, value, ok := chain.ParseTransfer(lg.Topics, lg.Data)
	if !ok {
		i.markEventStatus(lg, model.EventStatusDiscarded)
		return nil
	}
	// unbound contract: discard (new business registers via Bind, no indexer changes needed)
	b, bound := i.binding(lg.Address)
	if !bound {
		i.markEventStatus(lg, model.EventStatusDiscarded)
		return nil
	}
	// base-level generic validation: broadcast transaction event consistency (amount/tokenId compared against the
	// business document; mismatches produce a FUND_DIFF work order)
	amount := decimal.Zero
	var tokenID *big.Int
	if b.AsNFT {
		tokenID = value
	} else {
		amount = decimal.NewFromBigInt(value, -b.Decimals)
	}
	if verr := i.verifyBroadcastEvent(lg.TxHash, from, to, amount, tokenID); verr != nil {
		log.Printf("[indexer][alert] broadcast event validation error tx=%s: %v", lg.TxHash, verr)
	}
	// business event handling (deposit crediting etc., determined by the business-registered Handler)
	if b.Handler != nil {
		if herr := b.Handler(lg, from, to, value); herr != nil {
			return herr
		}
	}
	i.markEventStatus(lg, model.EventStatusProcessed)
	return nil
}

// persistEvent persists events idempotently: returns created=false for duplicates;
// events that reappear after a rollback (reorg re-include) are reset to PENDING to allow reprocessing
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
		Topic0:          topic0(lg.Topics), // anonymous events have empty topics; cannot index directly
		EventData:       b.String(),
		Status:          model.EventStatusPending,
	}
	res := i.db.Clauses(clause.OnConflict{DoNothing: true}).Create(&ev)
	if res.Error != nil {
		return false, res.Error
	}
	if res.RowsAffected == 0 {
		// already exists: reactivate if in rollback state (transaction repackaged after reorg)
		var exist model.ChainEventRaw
		if err := i.db.Where("tx_hash = ? AND log_index = ?", lg.TxHash, lg.LogIndex).First(&exist).Error; err == nil {
			if exist.Status == model.EventStatusRollback {
				i.db.Model(&model.ChainEventRaw{}).Where("id = ?", exist.ID).
					Updates(map[string]interface{}{"status": model.EventStatusPending, "block_hash": lg.BlockHash, "block_number": int64(lg.BlockNumber)})
				// business-side reactivation callback (e.g. deposit order ROLLBACK→WAIT_CONFIRM)
				if b, ok := i.binding(exist.ContractAddress); ok && b.Reactivate != nil {
					if rerr := b.Reactivate(lg.TxHash, int64(lg.LogIndex), int64(lg.BlockNumber)); rerr != nil {
						log.Printf("[indexer][alert] event reactivation callback error tx=%s: %v", lg.TxHash, rerr)
					}
				}
				return true, nil // return true: proceed with the dispatch logic below for reprocessing (Handler provides idempotent fallback)
			}
		}
		return false, nil
	}
	return true, nil
}

// verifyBroadcastEvent validates broadcast transaction event consistency (scenario 4: on-chain amount does not match the business document)
//   - usdc events: validate the receiving address and amount
//   - nft events: validate the tokenId
//     On mismatch: reject crediting semantics → generate a fund-difference work order (no automatic adjustment)
func (i *Indexer) verifyBroadcastEvent(txHash, from, to string, amount decimal.Decimal, tokenID *big.Int) error {
	btx, err := i.gw.FindByTxHash(txHash)
	if err != nil {
		return nil // not broadcast by this platform (e.g. transfers between external users), no validation needed
	}
	mismatch := ""
	switch btx.BizType {
	case model.BizTypeWithdraw:
		var order model.WithdrawOrder
		if err := i.db.First(&order, "id = ?", btx.BizID).Error; err != nil {
			return err
		}
		if order.TargetAddress != to || !order.Amount.Equal(amount) {
			mismatch = fmt.Sprintf("withdrawal order #%d expected to=%s amount=%s got to=%s amount=%s",
				order.ID, order.TargetAddress, order.Amount.String(), to, amount.String())
		}
	case model.BizTypeStableTransfer:
		var order model.StablecoinSettleOrder
		if err := i.db.First(&order, "id = ?", btx.BizID).Error; err != nil {
			return err
		}
		if order.ReceiverAddress != to || !order.Amount.Equal(amount) {
			mismatch = fmt.Sprintf("settlement order #%d expected to=%s amount=%s got to=%s amount=%s",
				order.ID, order.ReceiverAddress, order.Amount.String(), to, amount.String())
		}
	case model.BizTypeRwaMint:
		var issue model.RwaTokenIssue
		if err := i.db.First(&issue, "id = ?", btx.BizID).Error; err != nil {
			return err
		}
		if issue.ReceiverAddress != to || issue.TokenID.BigInt().Cmp(tokenID) != 0 {
			mismatch = fmt.Sprintf("issuance order #%d expected to=%s tokenId=%s got to=%s tokenId=%s",
				issue.ID, issue.ReceiverAddress, issue.TokenID.String(), to, tokenID.String())
		}
	case model.BizTypeRwaBurn:
		var apply model.RwaRedeemApply
		if err := i.db.First(&apply, "id = ?", btx.BizID).Error; err != nil {
			return err
		}
		if apply.TokenID.BigInt().Cmp(tokenID) != 0 {
			mismatch = fmt.Sprintf("redemption order #%d expected tokenId=%s got tokenId=%s",
				apply.ID, apply.TokenID.String(), tokenID.String())
		}
	}
	if mismatch != "" {
		_, _ = i.wo.Create(0, service.CreateParam{
			WorkType:    model.WorkTypeFundDiff,
			BizType:     btx.BizType,
			BizID:       btx.BizID,
			Description: "On-chain event does not match the business document, crediting under the original document semantics rejected: " + mismatch,
		})
	}
	return nil
}

// markEventStatus updates the event processing status (the event table status is a processing marker and may change)
func (i *Indexer) markEventStatus(lg chain.ChainLog, status string) {
	i.db.Model(&model.ChainEventRaw{}).
		Where("tx_hash = ? AND log_index = ?", lg.TxHash, lg.LogIndex).
		Update("status", status)
}
