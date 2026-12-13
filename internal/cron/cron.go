// Package cron scheduled jobs: pending timeout scan / daily balance snapshot / daily full reconciliation
package cron

import (
	"context"
	"log"
	"time"

	"github.com/robfig/cron/v3"

	"web3-asset-platform/internal/config"
	"web3-asset-platform/internal/gateway"
	"web3-asset-platform/internal/pkg/sysconf"
	"web3-asset-platform/internal/service"
)

// Cron is the scheduled job container
type Cron struct {
	c       *cron.Cron
	cfg     *config.Config
	sys     *sysconf.Store
	gw      *gateway.Gateway
	check   *service.CheckService
	ledger  *service.LedgerService
}

// New constructs the Cron container
func New(cfg *config.Config, sys *sysconf.Store, gw *gateway.Gateway, check *service.CheckService, ledger *service.LedgerService) *Cron {
	return &Cron{c: cron.New(cron.WithSeconds()), cfg: cfg, sys: sys, gw: gw, check: check, ledger: ledger}
}

// Start launches all scheduled jobs
func (cc *Cron) Start(ctx context.Context) {
	// 1. Broadcast transaction pending timeout scan (every minute; timeout threshold hot-reloadable from the admin console)
	_, err := cc.c.AddFunc("0 * * * * *", func() {
		minutes := cc.sys.Int64(sysconf.KeyPendingTimeoutMinutes, int64(cc.cfg.Gateway.PendingTimeoutMinutes))
		if err := cc.gw.ScanTimeout(time.Duration(minutes) * time.Minute); err != nil {
			log.Printf("[cron][alert] pending timeout scan error: %v", err)
		}
	})
	if err != nil {
		log.Printf("[cron] failed to register timeout scan: %v", err)
	}

	// 2. Daily balance snapshot (00:10)
	_, err = cc.c.AddFunc("0 10 0 * * *", func() {
		date := time.Now().AddDate(0, 0, -1).Format("2006-01-02")
		n, err := cc.ledger.SnapshotAll(date)
		if err != nil {
			log.Printf("[cron][alert] balance snapshot failed: %v", err)
			return
		}
		log.Printf("[cron] balance snapshot completed date=%s accounts=%d", date, n)
	})
	if err != nil {
		log.Printf("[cron] failed to register snapshot job: %v", err)
	}

	// 3. Daily full reconciliation (01:30): CEX custody wallets / RWA / stablecoin dedicated accounts
	_, err = cc.c.AddFunc("0 30 1 * * *", func() {
		if _, err := cc.check.RunAll(context.Background()); err != nil {
			log.Printf("[cron][alert] daily reconciliation error: %v", err)
		}
	})
	if err != nil {
		log.Printf("[cron] failed to register reconciliation job: %v", err)
	}

	cc.c.Start()
	log.Printf("[cron] scheduled jobs started")
}

// Stop halts the scheduler
func (cc *Cron) Stop() {
	ctx := cc.c.Stop()
	<-ctx.Done()
}
