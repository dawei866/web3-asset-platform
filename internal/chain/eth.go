package chain

import (
	"context"
	"crypto/ecdsa"
	"fmt"
	"math/big"
	"strings"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"

	"web3-asset-platform/internal/config"
)

// Standard contract method ABIs (used for pack/unpack)
const (
	erc20ABIJSON = `[{"inputs":[{"internalType":"address","name":"to","type":"address"},{"internalType":"uint256","name":"amount","type":"uint256"}],"name":"transfer","outputs":[{"internalType":"bool","name":"","type":"bool"}],"stateMutability":"nonpayable","type":"function"},{"inputs":[{"internalType":"address","name":"account","type":"address"}],"name":"balanceOf","outputs":[{"internalType":"uint256","name":"","type":"uint256"}],"stateMutability":"view","type":"function"},{"name":"totalSupply","outputs":[{"internalType":"uint256","name":"","type":"uint256"}],"stateMutability":"view","type":"function"}]`

	// The RWA NFT contract must implement mint(address,uint256)/burn(uint256) (third-party deployed contract)
	nftABIJSON = `[{"inputs":[{"internalType":"address","name":"to","type":"address"},{"internalType":"uint256","name":"tokenId","type":"uint256"}],"name":"mint","outputs":[],"stateMutability":"nonpayable","type":"function"},{"inputs":[{"internalType":"uint256","name":"tokenId","type":"uint256"}],"name":"burn","outputs":[],"stateMutability":"nonpayable","type":"function"},{"inputs":[{"internalType":"uint256","name":"tokenId","type":"uint256"}],"name":"ownerOf","outputs":[{"internalType":"address","name":"","type":"address"}],"stateMutability":"view","type":"function"},{"name":"totalSupply","outputs":[{"internalType":"uint256","name":"","type":"uint256"}],"stateMutability":"view","type":"function"}]`
)

// EthClient is the real Ethereum RPC implementation (e.g. the Sepolia testnet).
type EthClient struct {
	client   *ethclient.Client
	chainID  int64
	key      *ecdsa.PrivateKey
	fromAddr common.Address
	gasLimit uint64
	gasPrice *big.Int
	erc20ABI abi.ABI
	nftABI   abi.ABI
}

// NewEthClient connects to a real RPC node.
func NewEthClient(cfg *config.Config) (*EthClient, error) {
	client, err := ethclient.Dial(cfg.Chain.RpcURL)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to RPC node: %w", err)
	}
	erc20Parsed, err := abi.JSON(strings.NewReader(erc20ABIJSON))
	if err != nil {
		return nil, err
	}
	nftParsed, err := abi.JSON(strings.NewReader(nftABIJSON))
	if err != nil {
		return nil, err
	}
	ec := &EthClient{
		client:   client,
		chainID:  cfg.Chain.ChainID,
		erc20ABI: erc20Parsed,
		nftABI:   nftParsed,
		gasLimit: cfg.Gateway.GasLimit,
	}
	if cfg.Gateway.GasPriceWei != "" {
		if p, ok := new(big.Int).SetString(cfg.Gateway.GasPriceWei, 10); ok {
			ec.gasPrice = p
		}
	}
	// Signing private key (required for broadcasting transactions)
	if cfg.Chain.OperatorPrivateKey != "" {
		key, err := crypto.HexToECDSA(strings.TrimPrefix(cfg.Chain.OperatorPrivateKey, "0x"))
		if err != nil {
			return nil, fmt.Errorf("failed to parse private key: %w", err)
		}
		ec.key = key
		ec.fromAddr = crypto.PubkeyToAddress(key.PublicKey)
	}
	return ec, nil
}

// ChainID returns the chain ID (prefers the RPC response; falls back to the configured value on error).
func (e *EthClient) ChainID(ctx context.Context) (int64, error) {
	id, err := e.client.ChainID(ctx)
	if err != nil {
		return e.chainID, nil
	}
	return id.Int64(), nil
}

func (e *EthClient) BlockNumber(ctx context.Context) (uint64, error) {
	return e.client.BlockNumber(ctx)
}

func (e *EthClient) HeaderByNumber(ctx context.Context, number uint64) (*BlockHeader, error) {
	h, err := e.client.HeaderByNumber(ctx, new(big.Int).SetUint64(number))
	if err != nil {
		return nil, err
	}
	return &BlockHeader{Number: h.Number.Uint64(), Hash: h.Hash().Hex()}, nil
}

func (e *EthClient) FilterLogs(ctx context.Context, fromBlock, toBlock uint64, address string) ([]ChainLog, error) {
	q := ethereum.FilterQuery{
		FromBlock: new(big.Int).SetUint64(fromBlock),
		ToBlock:   new(big.Int).SetUint64(toBlock),
		Addresses: []common.Address{common.HexToAddress(address)},
	}
	logs, err := e.client.FilterLogs(ctx, q)
	if err != nil {
		return nil, err
	}
	out := make([]ChainLog, 0, len(logs))
	for _, l := range logs {
		out = append(out, ChainLog{
			BlockNumber: l.BlockNumber,
			BlockHash:   l.BlockHash.Hex(),
			TxHash:      l.TxHash.Hex(),
			LogIndex:    l.Index,
			Address:     strings.ToLower(l.Address.Hex()),
			Topics:      topicsToStrings(l.Topics),
			Data:        l.Data,
		})
	}
	return out, nil
}

func (e *EthClient) TxReceipt(ctx context.Context, txHash string) (*TxReceipt, bool, error) {
	r, err := e.client.TransactionReceipt(ctx, common.HexToHash(txHash))
	if err != nil {
		if err == ethereum.NotFound {
			return nil, false, nil
		}
		return nil, false, err
	}
	return &TxReceipt{
		TxHash:      txHash,
		BlockNumber: r.BlockNumber.Uint64(),
		BlockHash:   r.BlockHash.Hex(),
		Status:      r.Status,
	}, true, nil
}

func (e *EthClient) ERC20BalanceOf(ctx context.Context, contract, address string) (*big.Int, error) {
	data, err := e.erc20ABI.Pack("balanceOf", common.HexToAddress(address))
	if err != nil {
		return nil, err
	}
	out, err := e.client.CallContract(ctx, ethereum.CallMsg{
		To:   ptrAddr(common.HexToAddress(contract)),
		Data: data,
	}, nil)
	if err != nil {
		return nil, err
	}
	res, err := e.erc20ABI.Unpack("balanceOf", out)
	if err != nil || len(res) == 0 {
		return big.NewInt(0), err
	}
	if v, ok := res[0].(*big.Int); ok {
		return v, nil
	}
	return big.NewInt(0), nil
}

func (e *EthClient) NFTTotalSupply(ctx context.Context, contract string) (*big.Int, error) {
	data, err := e.nftABI.Pack("totalSupply")
	if err != nil {
		return nil, err
	}
	out, err := e.client.CallContract(ctx, ethereum.CallMsg{
		To:   ptrAddr(common.HexToAddress(contract)),
		Data: data,
	}, nil)
	if err != nil {
		return nil, err
	}
	res, err := e.nftABI.Unpack("totalSupply", out)
	if err != nil || len(res) == 0 {
		return big.NewInt(0), err
	}
	if v, ok := res[0].(*big.Int); ok {
		return v, nil
	}
	return big.NewInt(0), nil
}

func (e *EthClient) NFTOwnerOf(ctx context.Context, contract string, tokenID *big.Int) (string, error) {
	data, err := e.nftABI.Pack("ownerOf", tokenID)
	if err != nil {
		return "", err
	}
	out, err := e.client.CallContract(ctx, ethereum.CallMsg{
		To:   ptrAddr(common.HexToAddress(contract)),
		Data: data,
	}, nil)
	if err != nil {
		return "", err
	}
	res, err := e.nftABI.Unpack("ownerOf", out)
	if err != nil || len(res) == 0 {
		return "", err
	}
	if v, ok := res[0].(common.Address); ok {
		return strings.ToLower(v.Hex()), nil
	}
	return "", nil
}

func (e *EthClient) SubmitERC20Transfer(ctx context.Context, from, to, contract string, amount *big.Int) (string, error) {
	data, err := e.erc20ABI.Pack("transfer", common.HexToAddress(to), amount)
	if err != nil {
		return "", err
	}
	return e.sendContractTx(ctx, contract, data)
}

func (e *EthClient) SubmitMintNFT(ctx context.Context, contract, to string, tokenID *big.Int) (string, error) {
	data, err := e.nftABI.Pack("mint", common.HexToAddress(to), tokenID)
	if err != nil {
		return "", err
	}
	return e.sendContractTx(ctx, contract, data)
}

func (e *EthClient) SubmitBurnNFT(ctx context.Context, contract string, tokenID *big.Int) (string, error) {
	data, err := e.nftABI.Pack("burn", tokenID)
	if err != nil {
		return "", err
	}
	return e.sendContractTx(ctx, contract, data)
}

// sendContractTx assembles/signs/broadcasts a contract call transaction and returns the transaction hash.
func (e *EthClient) sendContractTx(ctx context.Context, contract string, data []byte) (string, error) {
	if e.key == nil {
		return "", fmt.Errorf("eth driver: operator_private_key not configured, cannot sign transactions")
	}
	nonce, err := e.client.PendingNonceAt(ctx, e.fromAddr)
	if err != nil {
		return "", err
	}
	gasPrice := e.gasPrice
	if gasPrice == nil {
		if gasPrice, err = e.client.SuggestGasPrice(ctx); err != nil {
			return "", err
		}
	}
	toAddr := common.HexToAddress(contract)
	tx := types.NewTransaction(nonce, toAddr, big.NewInt(0), e.gasLimit, gasPrice, data)
	signer := types.NewEIP155Signer(big.NewInt(e.chainID))
	signed, err := types.SignTx(tx, signer, e.key)
	if err != nil {
		return "", err
	}
	if err := e.client.SendTransaction(ctx, signed); err != nil {
		return "", err
	}
	h := signed.Hash().Hex()
	// normalize to lowercase
	return strings.ToLower(h), nil
}

// ---- helpers ----

func topicsToStrings(topics []common.Hash) []string {
	out := make([]string, 0, len(topics))
	for _, t := range topics {
		out = append(out, strings.ToLower(t.Hex()))
	}
	return out
}

func ptrAddr(a common.Address) *common.Address { return &a }

var _ Client = (*EthClient)(nil)
