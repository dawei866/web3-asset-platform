// 一次性诊断工具：输出关键表数据（事件/位点/充值单/余额/流水）
package main

import (
	"fmt"
	"log"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// scan 输出查询错误（Raw().Scan 的列名/表名错误默认静默，必须可见化）
func scan(db *gorm.DB, dst interface{}, sql string) {
	if err := db.Raw(sql).Scan(dst).Error; err != nil {
		fmt.Printf("!! 查询失败: %v (sql=%.80s)\n", err, sql)
	}
}

type evRow struct {
	BlockNumber int64
	BlockHash   string
	TxHash      string
	LogIndex    int
	Status      string
}

func main() {
	db, err := gorm.Open(postgres.Open("host=127.0.0.1 user=postgres password=postgres dbname=web3app port=54329 sslmode=disable"), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		log.Fatal(err)
	}
	var evs []evRow
	scan(db, &evs, `SELECT block_number,block_hash,tx_hash,log_index,status FROM t_chain_event_raw ORDER BY block_number,log_index LIMIT 20`)
	fmt.Println("── 事件表 ──")
	for _, e := range evs {
		fmt.Printf("blk=%d log=%d status=%s tx=%s hash=%s\n", e.BlockNumber, e.LogIndex, e.Status, short(e.TxHash), short(e.BlockHash))
	}
	type sp struct {
		ContractAddress string
		LastSyncedBlock int64
	}
	var sps []sp
	scan(db, &sps, `SELECT contract_address,last_synced_block FROM t_chain_sync_point`)
	fmt.Println("── 同步位点 ──")
	for _, s := range sps {
		fmt.Printf("%s -> %d\n", short(s.ContractAddress), s.LastSyncedBlock)
	}
	type ro struct {
		OrderNo, Status, FromAddress string
		Amount                        string
		TxHash                        string
		LogIndex                      int
	}
	var ros []ro
	// 注意：充值单无 block_number/block_hash（块信息在事件表），状态列名为 order_status
	scan(db, &ros, `SELECT order_no,order_status AS status,from_address,amount::text,tx_hash,log_index FROM t_recharge_order`)
	fmt.Println("── 充值单 ──")
	for _, r := range ros {
		fmt.Printf("%s %s amt=%s from=%s tx=%s log=%d\n", r.OrderNo, r.Status, r.Amount, short(r.FromAddress), short(r.TxHash), r.LogIndex)
	}
	type bal struct {
		ExternalUserID, AssetSymbol string
		Total, Frozen               string
	}
	// 注意：Raw().Scan 按 gorm 蛇形列名映射字段（Total→total），
	// SQL 结果列须用 AS 别名对齐，否则字段恒为空值
	var bs []bal
	scan(db, &bs, `SELECT a.external_user_id,b.asset_symbol,
		b.total_balance::text AS total, b.frozen_balance::text AS frozen
		FROM t_account_balance b JOIN t_account a ON a.id=b.account_id`)
	fmt.Println("── 余额 ──")
	for _, b := range bs {
		fmt.Printf("%s %s total=%s frozen=%s\n", short(b.ExternalUserID), b.AssetSymbol, b.Total, b.Frozen)
	}
	type fl struct {
		AccountID                     int64
		FlowNo, FlowType, AssetSymbol string
		Amount, Post                  string
	}
	var fs []fl
	scan(db, &fs, `SELECT account_id,flow_no,flow_type,asset_symbol,amount::text,post_balance::text AS post
		FROM t_fund_flow ORDER BY id LIMIT 15`)
	fmt.Println("── 流水 ──")
	for _, f := range fs {
		fmt.Printf("[acc=%d] %s %s %s amount=%s post=%s\n", f.AccountID, f.FlowNo, f.FlowType, f.AssetSymbol, f.Amount, f.Post)
	}
}

func short(s string) string {
	if len(s) > 14 {
		return s[:10] + ".." + s[len(s)-6:]
	}
	return s
}
