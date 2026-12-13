// Package gateway is the transaction gateway: assembles and broadcasts on-chain transactions,
// tracks the full lifecycle state machine, and handles failure callbacks.
// State machine: BROADCASTED → CONFIRMED → FINAL / FAILED / PENDING_TIMEOUT
package gateway

import (
	"context"
	"log"
	"math/big"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"

	"web3-asset-platform/internal/chain"
	"web3-asset-platform/internal/config"
	"web3-asset-platform/internal/model"
	"web3-asset-platform/internal/pkg/notify"
	"web3-asset-platform/internal/pkg/resilience"
	"web3-asset-platform/internal/pkg/sysconf"
)

// Callback is a business callback: bizID + new status + error message.
// Status values: CONFIRMED / FAILED / PENDING_TIMEOUT
type Callback func(bizID int64, status string, errMsg string)

// Gateway is the transaction gateway.
type Gateway struct {
	db        *gorm.DB
	client    chain.Client
	cfg       *config.Config
	sys       *sysconf.Store  // dynamic config (hot-reloadable confirmation thresholds)
	notifier  notify.Notifier // alert delivery
	mu        sync.RWMutex
	callbacks map[string][]Callback // bizType -> callbacks
}

// New constructs a gateway.
func New(db *gorm.DB, client chain.Client, cfg *config.Config, sys *sysconf.Store, notifier notify.Notifier) *Gateway {
	if notifier == nil {
		notifier = notify.LoggerNotifier{}
	}
	return &Gateway{db: db, client: client, cfg: cfg, sys: sys, notifier: notifier, callbacks: map[string][]Callback{}}
}

// RegisterCallback registers a business status callback (multiple allowed per bizType, executed in registration order).
func (g *Gateway) RegisterCallback(bizType string, cb Callback) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.callbacks[bizType] = append(g.callbacks[bizType], cb)
}

func (g *Gateway) fireCallbacks(bizType string, bizID int64, status, errMsg string) {
	g.mu.RLock()
	cbs := append([]Callback{}, g.callbacks[bizType]...)
	g.mu.RUnlock()
	for _, cb := range cbs {
		func() {
			defer func() {
				if r := recover(); r != nil {
					log.Printf("[gateway] callback panic bizType=%s bizID=%d: %v", bizType, bizID, r)
				}
			}()
			cb(bizID, status, errMsg)
		}()
	}
}

// ---- transaction submission (by business type) ----

// SubmitWithdraw submits a withdrawal on-chain (CEX hot wallet → user target address)
func (g *Gateway) SubmitWithdraw(bizID int64, to string, amountRaw *big.Int) (int64, error) {
	from := lower(g.cfg.Chain.HotWalletAddress)
	submit := func() (string, error) {
		return g.client.SubmitERC20Transfer(context.Background(), from, to, g.cfg.Chain.Contracts.USDC, amountRaw)
	}
	return g.submit(model.BizTypeWithdraw, bizID, from, to, "ERC20.transfer "+amountRaw.String(), submit)
}

// SubmitStableTransfer submits a stablecoin settlement transfer (stablecoin dedicated account → receiving address)
func (g *Gateway) SubmitStableTransfer(bizID int64, to string, amountRaw *big.Int) (int64, error) {
	from := lower(g.cfg.Chain.StableWalletAddress)
	submit := func() (string, error) {
		return g.client.SubmitERC20Transfer(context.Background(), from, to, g.cfg.Chain.Contracts.USDC, amountRaw)
	}
	return g.submit(model.BizTypeStableTransfer, bizID, from, to, "ERC20.transfer "+amountRaw.String(), submit)
}

// SubmitRwaMint mints an RWA certificate (Mint ERC721 → investor address)
func (g *Gateway) SubmitRwaMint(bizID int64, to string, tokenID *big.Int) (int64, error) {
	from := lower(g.cfg.Chain.StableWalletAddress)
	submit := func() (string, error) {
		return g.client.SubmitMintNFT(context.Background(), g.cfg.Chain.Contracts.RWANFT, to, tokenID)
	}
	return g.submit(model.BizTypeRwaMint, bizID, from, to, "ERC721.mint tokenId="+tokenID.String(), submit)
}

// SubmitRwaBurn burns an RWA certificate (redemption fully settled)
func (g *Gateway) SubmitRwaBurn(bizID int64, tokenID *big.Int) (int64, error) {
	from := lower(g.cfg.Chain.StableWalletAddress)
	submit := func() (string, error) {
		return g.client.SubmitBurnNFT(context.Background(), g.cfg.Chain.Contracts.RWANFT, tokenID)
	}
	return g.submit(model.BizTypeRwaBurn, bizID, from, lower(g.cfg.Chain.Contracts.RWANFT), "ERC721.burn tokenId="+tokenID.String(), submit)
}

// submit performs a unified submission: persist the state-machine record first, then broadcast; fires callbacks immediately on broadcast failure
func (g *Gateway) submit(bizType string, bizID int64, from, to, rawInput string, submitFn func() (string, error)) (int64, error) {
	rec := model.ChainBroadcastTx{
		BizType:     bizType,
		BizID:       bizID,
		ChainID:     g.cfg.Chain.ChainID,
		FromAddress: from,
		ToAddress:   to,
		GasLimit:    int64(g.cfg.Gateway.GasLimit),
		TxStatus:    model.TxStatusBroadcasted,
		RawInput:    rawInput,
	}
	if p, ok := new(big.Int).SetString(g.cfg.Gateway.GasPriceWei, 10); ok {
		rec.GasPrice = decimal.NewFromBigInt(p, 0)
	}
	if err := g.db.Create(&rec).Error; err != nil {
		return 0, err
	}
	// fault tolerance for unstable RPC: exponential backoff retry (3 attempts: 200ms/400ms/800ms); only mark FAILED when all fail
	var txHash string
	err := resilience.Do(3, 200*time.Millisecond, func() error {
		var serr error
		txHash, serr = submitFn()
		return serr
	})
	if err != nil {
		// broadcast failure: mark status failed and fire the business callback (e.g. unfreeze the withdrawal balance)
		g.db.Model(&model.ChainBroadcastTx{}).Where("id = ?", rec.ID).
			Updates(map[string]interface{}{
				"tx_status":   model.TxStatusFailed,
				"error_msg":   err.Error(),
				"update_time": gorm.Expr("now()"),
			})
		g.fireCallbacks(bizType, bizID, model.TxStatusFailed, err.Error())
		return rec.ID, err
	}
	if err := g.db.Model(&model.ChainBroadcastTx{}).Where("id = ?", rec.ID).
		Updates(map[string]interface{}{
			"tx_hash":     txHash,
			"update_time": gorm.Expr("now()"),
		}).Error; err != nil {
		return rec.ID, err
	}
	return rec.ID, nil
}

// SyncStatus advances the state machine (called by the indexer each round):
//
//	BROADCASTED →(confirmation threshold met) CONFIRMED →(final threshold) FINAL
//	receipt execution failure → FAILED
func (g *Gateway) SyncStatus(ctx context.Context, latestHeight uint64) error {
	var txs []model.ChainBroadcastTx
	if err := g.db.Where("tx_status IN ?", []string{model.TxStatusBroadcasted, model.TxStatusConfirmed}).Find(&txs).Error; err != nil {
		return err
	}
	for _, t := range txs {
		if t.TxHash == "" {
			continue // tx hash not yet obtained (submission interrupted)
		}
		receipt, found, err := g.client.TxReceipt(ctx, t.TxHash)
		if err != nil || !found {
			continue // not mined or query error: wait for next round/timeout scan
		}
		if receipt.Status == 0 {
			// on-chain execution failure (out of gas / contract revert)
			g.markFailed(t, "on-chain execution failed (receipt status=0)")
			continue
		}
		confirms := int64(latestHeight) - int64(receipt.BlockNumber) + 1
		if confirms < 1 {
			confirms = 1
		}
		finalThreshold := g.sys.Int64(sysconf.KeyFinalThreshold, int64(g.cfg.Chain.FinalThreshold))
		confirmThreshold := g.sys.Int64(sysconf.KeyConfirmThreshold, int64(g.cfg.Chain.ConfirmThreshold))
		switch {
		case confirms >= finalThreshold && t.TxStatus != model.TxStatusFinal:
			// final and irreversible
			g.db.Model(&model.ChainBroadcastTx{}).Where("id = ?", t.ID).
				Updates(map[string]interface{}{"tx_status": model.TxStatusFinal, "update_time": gorm.Expr("now()")})
		case confirms >= confirmThreshold && t.TxStatus == model.TxStatusBroadcasted:
			// reached the crediting confirmation threshold: CONFIRMED + business callback
			if err := g.db.Model(&model.ChainBroadcastTx{}).Where("id = ? AND tx_status = ?", t.ID, model.TxStatusBroadcasted).
				Updates(map[string]interface{}{"tx_status": model.TxStatusConfirmed, "update_time": gorm.Expr("now()")}).Error; err == nil {
				log.Printf("[gateway] tx confirmed biz=%s bizID=%d tx=%s confirms=%d", t.BizType, t.BizID, t.TxHash, confirms)
				g.fireCallbacks(t.BizType, t.BizID, model.TxStatusConfirmed, "")
			}
		}
	}
	return nil
}

// markFailed handles a failed transaction.
func (g *Gateway) markFailed(t model.ChainBroadcastTx, reason string) {
	err := g.db.Model(&model.ChainBroadcastTx{}).Where("id = ? AND tx_status IN ?", t.ID,
		[]string{model.TxStatusBroadcasted, model.TxStatusConfirmed}).
		Updates(map[string]interface{}{
			"tx_status":   model.TxStatusFailed,
			"error_msg":   reason,
			"update_time": gorm.Expr("now()"),
		}).Error
	if err == nil {
		log.Printf("[gateway] tx FAILED biz=%s bizID=%d tx=%s reason=%s", t.BizType, t.BizID, t.TxHash, reason)
		g.fireCallbacks(t.BizType, t.BizID, model.TxStatusFailed, reason)
	}
}

// ScanTimeout scans for pending timeouts (cron job): timeout alerts + manual decision (resend/cancel)
func (g *Gateway) ScanTimeout(timeout time.Duration) error {
	deadline := time.Now().Add(-timeout)
	var txs []model.ChainBroadcastTx
	if err := g.db.Where("tx_status = ? AND create_time < ?", model.TxStatusBroadcasted, deadline).Find(&txs).Error; err != nil {
		return err
	}
	for _, t := range txs {
		err := g.db.Model(&model.ChainBroadcastTx{}).Where("id = ? AND tx_status = ?", t.ID, model.TxStatusBroadcasted).
			Updates(map[string]interface{}{"tx_status": model.TxStatusPendingTimeout, "update_time": gorm.Expr("now()")}).Error
		if err == nil {
			log.Printf("[gateway][alert] tx pending timeout biz=%s bizID=%d tx=%s", t.BizType, t.BizID, t.TxHash)
			g.notifier.Notify("Transaction pending timeout",
				"bizType="+t.BizType+" document#"+fmtInt(t.BizID)+" tx="+t.TxHash+", funds remain frozen, manual decision required to resend or cancel")
			g.fireCallbacks(t.BizType, t.BizID, model.TxStatusPendingTimeout, "pending timeout")
		}
	}
	return nil
}

// FindByTxHash looks up a record by transaction hash (used for event validation).
func (g *Gateway) FindByTxHash(txHash string) (*model.ChainBroadcastTx, error) {
	var t model.ChainBroadcastTx
	err := g.db.Where("tx_hash = ?", txHash).First(&t).Error
	return &t, err
}

func lower(s string) string { return strings.ToLower(s) }

func fmtInt(n int64) string { return strconv.FormatInt(n, 10) }
