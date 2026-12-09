// 链上部署工具：genkey 生成 operator 测试钱包；deploy 自动部署两个测试合约到 Sepolia
// 用法：
//   deploy genkey                          # 生成钱包（输出私钥与地址）
//   OPERATOR_KEY=0x.. RPC_URL=... deploy   # 部署 TestUSDC/TestRwaNFT，输出合约地址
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
			fmt.Fprintf(os.Stderr, "部署失败: %v\n", err)
			os.Exit(1)
		}
	default:
		fmt.Println("用法: deploy genkey | deploy")
		os.Exit(1)
	}
}

// genKey 生成 secp256k1 测试钱包
func genKey() {
	key, err := crypto.GenerateKey()
	if err != nil {
		panic(err)
	}
	fmt.Printf("operator_private_key=0x%s\noperator_address=%s\n",
		hex.EncodeToString(crypto.FromECDSA(key)), crypto.PubkeyToAddress(key.PublicKey).Hex())
}

// deploy 部署两个测试合约（按序广播，等待回执）
func deploy() error {
	pk := strings.TrimPrefix(os.Getenv("OPERATOR_KEY"), "0x")
	rpc := os.Getenv("RPC_URL")
	binDir := os.Getenv("BIN_DIR")
	if binDir == "" {
		binDir = "localchain/build" // 默认：仓库根下 localchain/compile.js 的产物目录
	}
	if pk == "" || rpc == "" {
		return fmt.Errorf("需要环境变量 OPERATOR_KEY 与 RPC_URL")
	}
	key, err := crypto.HexToECDSA(pk)
	if err != nil {
		return err
	}
	from := crypto.PubkeyToAddress(key.PublicKey)
	ctx := context.Background()
	client, err := ethclient.DialContext(ctx, rpc)
	if err != nil {
		return fmt.Errorf("连接RPC失败: %w", err)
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
	gasPrice := big.NewInt(2_000_000_000) // 2 gwei（Sepolia 现行远高于底价，确保快速打包）

	for _, name := range []string{"TestUSDC", "TestRwaNFT"} {
		code, err := os.ReadFile(binDir + "\\" + name + ".bin")
		if err != nil {
			return fmt.Errorf("读取 %s 字节码失败: %w", name, err)
		}
		data := common.Hex2Bytes(strings.TrimPrefix(strings.TrimSpace(string(code)), "0x"))
		tx := types.NewContractCreation(nonce, big.NewInt(0), 3_000_000, gasPrice, data)
		signed, err := types.SignTx(tx, types.LatestSignerForChainID(chainID), key)
		if err != nil {
			return err
		}
		if err := client.SendTransaction(ctx, signed); err != nil {
			return fmt.Errorf("广播 %s 失败: %w", name, err)
		}
		fmt.Printf("[%s] 已广播 tx=%s 等待打包...\n", name, signed.Hash().Hex())
		addr, err := waitMined(ctx, client, signed.Hash())
		if err != nil {
			return err
		}
		fmt.Printf("[%s] 部署成功 address=%s\n", name, addr.Hex())
		nonce++
	}
	return nil
}

// waitMined 轮询交易回执（15s 间隔，最长 5 分钟）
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
				return common.Address{}, fmt.Errorf("交易链上执行失败 tx=%s", hash.Hex())
			}
			return receipt.ContractAddress, nil
		}
		fmt.Println("  等待区块打包中...")
	}
	return common.Address{}, fmt.Errorf("等待超时 tx=%s", hash.Hex())
}

var _ = ethereum.NotFound // 保留依赖引用
