// 一次性运维工具：reset 清空业务数据（保留用户/角色/配置，seed 将自动重建）| map 更新演示用户链上地址映射
package main

import (
	"fmt"
	"log"
	"os"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func main() {
	db, err := gorm.Open(postgres.Open("host=127.0.0.1 user=postgres password=postgres dbname=web3app port=54329 sslmode=disable"), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		log.Fatalf("连接失败: %v", err)
	}
	cmd := "map"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	switch cmd {
	case "reset":
		const tables = `t_account,t_account_balance,t_fund_flow,t_chain_event_raw,t_chain_sync_point,
			t_recharge_order,t_withdraw_order,t_rwa_asset,t_rwa_token_issue,t_rwa_redeem_apply,
			t_stablecoin_settle_order,t_check_record,t_work_order,t_chain_broadcast_tx,
			t_account_snapshot,t_address_blacklist`
		if err := db.Exec("TRUNCATE " + tables + " RESTART IDENTITY CASCADE").Error; err != nil {
			log.Fatalf("清库失败: %v", err)
		}
		fmt.Println("业务数据已清空（用户/角色/配置保留，服务启动后 seed 自动重建）")
	case "map":
		res := db.Exec(`UPDATE t_account SET external_user_id = '0x70997970c51812dc3a010c7d01b50e0d17dc79c8', memo = '演示用户1(本地链账户#1)' WHERE external_user_id = '0xa111111111111111111111111111111111111111'`)
		if res.Error != nil {
			log.Fatalf("更新失败: %v", res.Error)
		}
		fmt.Printf("账户映射更新完成 rows=%d\n", res.RowsAffected)
	default:
		fmt.Println("用法: mapuser reset | mapuser map")
	}
}
