// 用户侧链上操作脚本（模拟外部用户）：mint 发放测试币 / recharge 模拟充值 / balance 查询
// 用法：node userops.js <mint|recharge|balance|nftmint> [参数]
const { ethers } = require('ethers');

const RPC = 'http://127.0.0.1:8545';
const USDC = '0x5FbDB2315678afecb367f032d93F642f64180aa3';
const HOT = '0xf39Fd6e51aad88F6F4ce6aB8827279cffFb92266'; // 平台热钱包（账户#0）
const ACC0_KEY = '0xac0974bec39a17e36ba4a6b4d238ff944bacb478cbed5efcae784d7bf4f2ff80'; // operator
const ACC1_KEY = '0x59c6995e998f97a5a0044966f0945389dc9e86dae88c7a8412f4603b6b78690d'; // 模拟用户1
const ACC2_KEY = '0x59c6995e998f97a5a0044966f0945389dc9e86dae88c7a8412f4603b6b78690d';

const ERC20_ABI = [
  'function mint(address to, uint256 amount)',
  'function transfer(address to, uint256 amount) returns (bool)',
  'function balanceOf(address) view returns (uint256)',
];

async function main() {
  const [cmd, arg1, arg2] = process.argv.slice(2);
  const provider = new ethers.JsonRpcProvider(RPC);

  if (cmd === 'mint') {
    // operator 向 arg1 地址发放 arg2(整数USDC) 测试币
    const c = new ethers.Contract(USDC, ERC20_ABI, new ethers.Wallet(ACC0_KEY, provider));
    const tx = await c.mint(arg1, ethers.parseUnits(arg2 || '10000', 6));
    await tx.wait();
    console.log(`mint ${arg2 || '10000'} USDC -> ${arg1}  tx=${tx.hash}`);
  } else if (cmd === 'recharge') {
    // 账户#1(用户) 向热钱包转 arg1(整数USDC)：即"用户充值"
    const c = new ethers.Contract(USDC, ERC20_ABI, new ethers.Wallet(ACC1_KEY, provider));
    const tx = await c.transfer(HOT, ethers.parseUnits(arg1, 6));
    await tx.wait();
    console.log(`recharge ${arg1} USDC -> HOT(${HOT})  tx=${tx.hash}`);
  } else if (cmd === 'balance') {
    const c = new ethers.Contract(USDC, ERC20_ABI, provider);
    const v = await c.balanceOf(ethers.getAddress(arg1));
    console.log(`balance(${arg1}) = ${ethers.formatUnits(v, 6)} USDC`);
  } else if (cmd === 'mine') {
    // 手动出 n 个块（推进充值确认数；默认 5）
    const n = parseInt(arg1 || '5', 10);
    for (let i = 0; i < n; i++) {
      await provider.send('evm_mine', []);
    }
    console.log(`mined ${n} blocks`);
  } else if (cmd === 'who') {
    for (const [i, k] of [[0, ACC0_KEY], [1, ACC1_KEY]]) {
      console.log(`Account#${i}: ${new ethers.Wallet(k).address}`);
    }
  } else {
    console.log('用法: node userops.js <who|mint <addr> <n>|recharge <n>|balance <addr>>');
  }
}
main().catch(e => { console.error(e.shortMessage || e.message); process.exit(1); });
