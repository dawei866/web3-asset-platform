// On-chain deployment tool: genkey generates an operator test wallet; deploy deploys the two test contracts to Sepolia
// Usage:
//   deploy genkey                          # generate a wallet (prints the private key and address)
//   OPERATOR_KEY=0x.. RPC_URL=... deploy   # deploy TestUSDC/TestRwaNFT, prints contract addresses
package main

import (
	"context"
	"encoding/hex"
	"fmt"
	"math/big"
	"os"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
)

func main() {
	cmd := "deploy"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	switch cmd {
	case "genkey":
		genKey()
	case "deploy":
		if err := deploy(); err != nil {
			fmt.Fprintf(os.Stderr, "deploy failed: %v\n", err)
			os.Exit(1)
		}
	default:
		fmt.Println("usage: deploy genkey | deploy")
		os.Exit(1)
	}
}

// genKey generates a secp256k1 test wallet
func genKey() {
	key, err := crypto.GenerateKey()
	if err != nil {
		panic(err)
	}
	fmt.Printf("operator_private_key=0x%s\noperator_address=%s\n",
		hex.EncodeToString(crypto.FromECDSA(key)), crypto.PubkeyToAddress(key.PublicKey).Hex())
}

// deploy deploys the two test contracts (broadcast in order, wait for receipts)
func deploy() error {
	pk := strings.TrimPrefix(os.Getenv("OPERATOR_KEY"), "0x")
	rpc := os.Getenv("RPC_URL")
	binDir := os.Getenv("BIN_DIR")
	if binDir == "" {
		binDir = "localchain/build" // default: output dir of localchain/compile.js at the repo root
	}
	if pk == "" || rpc == "" {
		return fmt.Errorf("environment variables OPERATOR_KEY and RPC_URL are required")
	}
	key, err := crypto.HexToECDSA(pk)
	if err != nil {
		return err
	}
	from := crypto.PubkeyToAddress(key.PublicKey)
	ctx := context.Background()
	client, err := ethclient.DialContext(ctx, rpc)
	if err != nil {
		return fmt.Errorf("failed to connect to RPC: %w", err)
	}
	defer client.Close()
	chainID, err := client.ChainID(ctx)
	if err != nil {
		return err
	}
	nonce, err := client.PendingNonceAt(ctx, from)
	if err != nil {
		return err
	}
	gasPrice := big.NewInt(2_000_000_000) // 2 gwei (well above the current Sepolia floor to ensure fast inclusion)

	for _, name := range []string{"TestUSDC", "TestRwaNFT"} {
		code, err := os.ReadFile(binDir + "\\" + name + ".bin")
		if err != nil {
			return fmt.Errorf("failed to read bytecode for %s: %w", name, err)
		}
		data := common.Hex2Bytes(strings.TrimPrefix(strings.TrimSpace(string(code)), "0x"))
		tx := types.NewContractCreation(nonce, big.NewInt(0), 3_000_000, gasPrice, data)
		signed, err := types.SignTx(tx, types.LatestSignerForChainID(chainID), key)
		if err != nil {
			return err
		}
		if err := client.SendTransaction(ctx, signed); err != nil {
			return fmt.Errorf("failed to broadcast %s: %w", name, err)
		}
		fmt.Printf("[%s] broadcast tx=%s, waiting for inclusion...\n", name, signed.Hash().Hex())
		addr, err := waitMined(ctx, client, signed.Hash())
		if err != nil {
			return err
		}
		fmt.Printf("[%s] deployed address=%s\n", name, addr.Hex())
		nonce++
	}
	return nil
}

// waitMined polls for the transaction receipt (15s interval, up to 5 minutes)
func waitMined(ctx context.Context, client *ethclient.Client, hash common.Hash) (common.Address, error) {
	deadline := time.Now().Add(5 * time.Minute)
	for time.Now().Before(deadline) {
		time.Sleep(15 * time.Second)
		_, isPending, err := client.TransactionByHash(ctx, hash)
		if err == nil && !isPending {
			receipt, err := client.TransactionReceipt(ctx, hash)
			if err != nil {
				return common.Address{}, err
			}
			if receipt.Status == 0 {
				return common.Address{}, fmt.Errorf("transaction failed on-chain tx=%s", hash.Hex())
			}
			return receipt.ContractAddress, nil
		}
		fmt.Println("  waiting for block inclusion...")
	}
	return common.Address{}, fmt.Errorf("timed out waiting for tx=%s", hash.Hex())
}

var _ = ethereum.NotFound // keep the dependency reference
