// Local development chain config: auto-mines a block every 2s (with or without transactions) so deposit confirmations keep advancing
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
        auto: true, // Mine immediately on each transaction (an interval-based empty-block sequence makes Hardhat rebuild historical block hashes, falsely triggering the indexer's rollback detection)
      },
      accounts: {
        count: 20,
        defaultBalance: 10000, // 10000 ETH pre-funded per account
      },
    },
  },
};
