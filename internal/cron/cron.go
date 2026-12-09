// Package cron 定时任务：pending超时扫描 / 每日余额快照 / 每日全量对账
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

// Cron 定时任务容器
type Cron struct {
	c       *cron.Cron
	cfg     *config.Config
	sys     *sysconf.Store
	gw      *gateway.Gateway
	check   *service.CheckService
	ledger  *service.LedgerService
}

// New 构造
func New(cfg *config.Config, sys *sysconf.Store, gw *gateway.Gateway, check *service.CheckService, ledger *service.LedgerService) *Cron {
	return &Cron{c: cron.New(cron.WithSeconds()), cfg: cfg, sys: sys, gw: gw, check: check, ledger: ledger}
}

// Start 启动全部定时任务
func (cc *Cron) Start(ctx context.Context) {
	// 1. 广播交易 pending 超时扫描（每分钟；超时阈值后台动态可配）
	_, err := cc.c.AddFunc("0 * * * * *", func() {
		minutes := cc.sys.Int64(sysconf.KeyPendingTimeoutMinutes, int64(cc.cfg.Gateway.PendingTimeoutMinutes))
		if err := cc.gw.ScanTimeout(time.Duration(minutes) * time.Minute); err != nil {
			log.Printf("[cron][告警] pending超时扫描异常: %v", err)
		}
	})
	if err != nil {
		log.Printf("[cron] 注册超时扫描失败: %v", err)
	}

	// 2. 每日余额快照（凌晨 00:10）
	_, err = cc.c.AddFunc("0 10 0 * * *", func() {
		date := time.Now().AddDate(0, 0, -1).Format("2006-01-02")
		n, err := cc.ledger.SnapshotAll(date)
		if err != nil {
			log.Printf("[cron][告警] 余额快照失败: %v", err)
			return
		}
		log.Printf("[cron] 余额快照完成 date=%s accounts=%d", date, n)
	})
	if err != nil {
		log.Printf("[cron] 注册快照任务失败: %v", err)
	}

	// 3. 每日全量对账（凌晨 01:30）：CEX托管钱包 / RWA / 稳定币专户
	_, err = cc.c.AddFunc("0 30 1 * * *", func() {
		if _, err := cc.check.RunAll(context.Background()); err != nil {
			log.Printf("[cron][告警] 每日对账异常: %v", err)
		}
	})
	if err != nil {
		log.Printf("[cron] 注册对账任务失败: %v", err)
	}

	cc.c.Start()
	log.Printf("[cron] 定时任务已启动")
}

// Stop 停止
func (cc *Cron) Stop() {
	ctx := cc.c.Stop()
	<-ctx.Done()
}
