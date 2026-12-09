// solc 编译脚本：编译两个测试合约，输出部署字节码（.bin）与 ABI（.abi）
const solc = require('solc');
const fs = require('fs');
const path = require('path');

const deployDir = path.join(__dirname, '..', 'deploy'); // 合约源码目录（仓库 deploy/）
const outDir = path.join(__dirname, 'build');           // 编译产物输出 localchain/build/
fs.mkdirSync(outDir, { recursive: true });

const contracts = {
  TestUSDC: fs.readFileSync(path.join(deployDir, 'TestUSDC.sol'), 'utf8'),
  TestRwaNFT: fs.readFileSync(path.join(deployDir, 'TestRwaNFT.sol'), 'utf8'),
};

for (const [name, src] of Object.entries(contracts)) {
  const file = `${name}.sol`;
  const input = {
    language: 'Solidity',
    sources: { [file]: { content: src } },
    settings: {
      optimizer: { enabled: true, runs: 200 },
      outputSelection: { '*': { '*': ['evm.bytecode.object', 'abi'] } },
    },
  };
  const out = JSON.parse(solc.compile(JSON.stringify(input)));
  if (out.errors && out.errors.some(e => e.severity === 'error')) {
    console.error(`[${name}] 编译失败:\n` + out.errors.filter(e => e.severity === 'error').join('\n'));
    process.exit(1);
  }
  const c = out.contracts[file][name];
  fs.writeFileSync(path.join(outDir, `${name}.bin`), '0x' + c.evm.bytecode.object);
  fs.writeFileSync(path.join(outDir, `${name}.abi`), JSON.stringify(c.abi, null, 2));
  console.log(`[${name}] OK  bytecode=${(c.evm.bytecode.object.length / 2).toFixed(0)}B`);
}
