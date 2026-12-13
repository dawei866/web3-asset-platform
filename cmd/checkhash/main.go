// One-off probe: compares event-table hashes vs go-ethereum HeaderByNumber hashes vs raw RPC
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math/big"
	"net/http"

	"github.com/ethereum/go-ethereum/ethclient"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type evRow struct {
	BlockNumber int64
	BlockHash   string
	TxHash      string
}

type rpcResp struct {
	Result struct {
		Hash string `json:"hash"`
	} `json:"result"`
}

func main() {
	ctx := context.Background()
	db, err := gorm.Open(postgres.Open("host=127.0.0.1 user=postgres password=postgres dbname=web3app port=54329 sslmode=disable"), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		log.Fatal(err)
	}
	var evs []evRow
	db.Raw(`SELECT block_number,block_hash,tx_hash FROM t_chain_event_raw ORDER BY block_number`).Scan(&evs)

	client, err := ethclient.DialContext(ctx, "http://127.0.0.1:8545")
	if err != nil {
		log.Fatal(err)
	}
	for _, ev := range evs {
		h, err := client.HeaderByNumber(ctx, big.NewInt(ev.BlockNumber))
		got := "<err:" + fmt.Sprint(err) + ">"
		if err == nil {
			got = h.Hash().Hex()
		}
		match := "match"
		if got != ev.BlockHash {
			match = "★mismatch"
		}
		fmt.Printf("blk=%-3d db=%s goeth=%s %s tx=%s\n", ev.BlockNumber, short(ev.BlockHash), short(got), match, short(ev.TxHash))
	}
	// raw HTTP RPC cross-check (latest block)
	body, _ := json.Marshal(map[string]interface{}{"jsonrpc": "2.0", "id": 1, "method": "eth_getBlockByNumber", "params": []interface{}{"latest", false}})
	resp, err := http.Post("http://127.0.0.1:8545", "application/json", bytes.NewReader(body))
	if err == nil {
		var r rpcResp
		_ = json.NewDecoder(resp.Body).Decode(&r)
		resp.Body.Close()
		fmt.Printf("rawRPC latest hash=%s\n", short(r.Result.Hash))
	}
}

func short(s string) string {
	if len(s) > 16 {
		return s[:12] + ".." + s[len(s)-6:]
	}
	return s
}
