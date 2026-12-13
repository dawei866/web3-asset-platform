// One-off ops tool: reset clears business data (keeps users/roles/config; seed rebuilds automatically) | map updates the demo user's on-chain address mapping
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
		log.Fatalf("failed to connect: %v", err)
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
			log.Fatalf("failed to truncate tables: %v", err)
		}
		fmt.Println("business data cleared (users/roles/config kept; seed rebuilds automatically on server startup)")
	case "map":
		res := db.Exec(`UPDATE t_account SET external_user_id = '0x70997970c51812dc3a010c7d01b50e0d17dc79c8', memo = 'Demo User 1 (local chain account #1)' WHERE external_user_id = '0xa111111111111111111111111111111111111111'`)
		if res.Error != nil {
			log.Fatalf("update failed: %v", res.Error)
		}
		fmt.Printf("account mapping updated rows=%d\n", res.RowsAffected)
	default:
		fmt.Println("usage: mapuser reset | mapuser map")
	}
}
