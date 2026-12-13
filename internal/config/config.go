package config

import (
	"os"

	"github.com/shopspring/decimal"
	"gopkg.in/yaml.v3"
)

// Config is the global configuration, matching config.yaml
type Config struct {
	Server struct {
		Port int `yaml:"port"`
	} `yaml:"server"`

	Database struct {
		DSN              string `yaml:"dsn"`
		AutoInit         bool   `yaml:"auto_init"`
		Embedded         bool   `yaml:"embedded"` // run PostgreSQL in-process (no local install needed)
		EmbeddedPort     int    `yaml:"embedded_port"`
		EmbeddedDataPath string `yaml:"embedded_data_path"`
	} `yaml:"database"`

	Redis struct {
		Addr     string `yaml:"addr"`
		Password string `yaml:"password"`
		DB       int    `yaml:"db"`
	} `yaml:"redis"`

	JWT struct {
		Secret      string `yaml:"secret"`
		ExpireHours int    `yaml:"expire_hours"`
	} `yaml:"jwt"`

	Chain struct {
		Driver               string `yaml:"driver"` // mock | eth
		ChainID              int64  `yaml:"chain_id"`
		RpcURL               string `yaml:"rpc_url"`
		BlockPollSeconds     int    `yaml:"block_poll_seconds"`
		SyncBatchBlocks      uint64 `yaml:"sync_batch_blocks"`
		ConfirmThreshold     int    `yaml:"confirm_threshold"`
		FinalThreshold       int    `yaml:"final_threshold"`
		MockBlockIntervalMs  int    `yaml:"mock_block_interval_ms"`
		ReorgCheck           *bool  `yaml:"reorg_check"` // per-block hash rollback detection; disable if simulated chains like Hardhat report unstable hashes (enabled by default)
		HotWalletAddress     string `yaml:"hot_wallet_address"`
		StableWalletAddress  string `yaml:"stable_wallet_address"`
		OperatorPrivateKey   string `yaml:"operator_private_key"`
		TokenDecimals        int32  `yaml:"token_decimals"`
		Contracts            struct {
			USDC   string `yaml:"usdc"`
			RWANFT string `yaml:"rwa_nft"`
		} `yaml:"contracts"`
	} `yaml:"chain"`

	Risk struct {
		WithdrawSingleLimit string `yaml:"withdraw_single_limit"`
		WithdrawDailyLimit   string `yaml:"withdraw_daily_limit"`
	} `yaml:"risk"`

	Gateway struct {
		PendingTimeoutMinutes int    `yaml:"pending_timeout_minutes"`
		GasLimit              uint64 `yaml:"gas_limit"`
		GasPriceWei           string `yaml:"gas_price_wei"`
	} `yaml:"gateway"`

	Alert struct {
		WebhookURL string `yaml:"webhook_url"` // outgoing alert webhook (Feishu/DingTalk/self-hosted); empty = process log only
	} `yaml:"alert"`

	SeedDemo bool `yaml:"seed_demo"`

	Log struct {
		Level string `yaml:"level"`
	} `yaml:"log"`
}

// WithdrawSingleLimitDec returns the per-withdrawal limit
func (c *Config) WithdrawSingleLimitDec() decimal.Decimal {
	d, err := decimal.NewFromString(c.Risk.WithdrawSingleLimit)
	if err != nil {
		return decimal.NewFromInt(10000)
	}
	return d
}

// WithdrawDailyLimitDec returns the daily cumulative withdrawal limit
func (c *Config) WithdrawDailyLimitDec() decimal.Decimal {
	d, err := decimal.NewFromString(c.Risk.WithdrawDailyLimit)
	if err != nil {
		return decimal.NewFromInt(100000)
	}
	return d
}

// Load reads the config file; defaults to ./config.yaml when path is empty
func Load(path string) (*Config, error) {
	if path == "" {
		path = "config.yaml"
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	cfg := &Config{}
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, err
	}
	if cfg.Server.Port == 0 {
		cfg.Server.Port = 8080
	}
	if cfg.Chain.BlockPollSeconds <= 0 {
		cfg.Chain.BlockPollSeconds = 5
	}
	if cfg.Chain.SyncBatchBlocks == 0 {
		cfg.Chain.SyncBatchBlocks = 20
	}
	if cfg.Chain.ConfirmThreshold <= 0 {
		cfg.Chain.ConfirmThreshold = 3
	}
	if cfg.Chain.FinalThreshold <= cfg.Chain.ConfirmThreshold {
		cfg.Chain.FinalThreshold = cfg.Chain.ConfirmThreshold * 2
	}
	if cfg.Chain.MockBlockIntervalMs <= 0 {
		cfg.Chain.MockBlockIntervalMs = 2000
	}
	if cfg.JWT.ExpireHours <= 0 {
		cfg.JWT.ExpireHours = 12
	}
	if cfg.Gateway.PendingTimeoutMinutes <= 0 {
		cfg.Gateway.PendingTimeoutMinutes = 30
	}
	if cfg.Chain.TokenDecimals == 0 {
		cfg.Chain.TokenDecimals = 6
	}
	return cfg, nil
}
