// 本地开发链配置：间隔 2s 自动出块（无论有无交易），保证充值确认数可持续推进
require('@nomicfoundation/hardhat-ethers');

module.exports = {
  solidity: {
    version: '0.8.28',
    settings: { optimizer: { enabled: true, runs: 200 } },
  },
  networks: {
    hardhat: {
      chainId: 31337,
      mining: {
        auto: true, // 按交易即时出块（interval 空块序列会导致 Hardhat 历史块哈希重建，误触发索引器回滚检测）
      },
      accounts: {
        count: 20,
        defaultBalance: 10000, // 每账户预置 10000 ETH
      },
    },
  },
};
