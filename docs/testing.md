# Web3资产业务中台 — 功能实现与测试用例文档

> 对应代码：`asset-platform/`（Go 1.22 / Gin / Gorm / PostgreSQL / go-ethereum / Cron）
> 规格来源：《需求文档》《技术架构设计》《接口与表设计》三份文档
> 架构模式：公共底座中台 + 可插拔业务模块（4A架构），单服务单体模块化
> 状态：`go build` / `go vet` 全过，**全部测试用例通过**（纯逻辑单测 + 六大集成测试）

---

## 一、项目结构总览

```
asset-platform/
├── cmd/server/main.go        # 装配入口：配置→DB→链客户端→服务注入→回调注册→种子→索引器→cron→HTTP
├── config.yaml               # 运行配置（mock/eth 驱动、阈值、限额、种子开关）
├── scripts/init.sql          # 18张表DDL + 资金流水DB级防改触发器
├── internal/
│   ├── config/               # yaml配置 + 默认值兜底
│   ├── model/                # 18张表Gorm模型 + 状态机常量 + 提现流转守卫
│   ├── database/             # gorm连接 + 幂等建表（splitSQL支持$$dollar-quoting）
│   ├── chain/                # 链交互抽象：Client接口 + MockChain（内存模拟链）+ EthClient（真实RPC）
│   ├── indexer/              # 链事件索引器：轮询/解析/幂等/断点续跑/回滚检测
│   ├── gateway/              # 交易网关：组装/广播/状态机追踪/超时扫描/业务回调
│   ├── service/              # 台账/风控/工单/充值/提现/RWA/稳定币结算/对账/登录/种子
│   ├── api/                  # 全部HTTP handler
│   ├── router/               # 路由注册 + RBAC权限矩阵
│   ├── middleware/           # JWT认证 + 角色拦截 + 用户上下文
│   ├── cron/                 # 定时任务（超时扫描/每日快照/每日全量对账）
│   ├── pkg/                  # e错误码 / resp统一返回体 / jwtx / u工具
│   ├── testutil/             # 集成测试基础设施（嵌入式PG + 服务装配图）
│   └── inttest/              # 六大集成测试用例
├── Makefile                  # build/run/test/test-unit/test-int
```

---

## 二、功能实现清单

### 2.1 公共底座（全局复用）

| 模块 | 实现文件 | 功能点 |
|---|---|---|
| 链事件索引器 | `internal/indexer/indexer.go` | 区间轮询同步（lastBlock+1 续跑）；ERC20/ERC721 Transfer 事件 ABI 解析；(tx_hash, log_index) 唯一约束幂等入库；**链重组检测**（比对已入库事件 block_hash 与当前 HeaderByNumber，受影响事件置 ROLLBACK、同步位点重置、充值单冲红回退、生成 BLOCK_ROLLBACK 汇总+逐单工单）；广播类事件金额/地址/接收人与业务单据对账校验，不符落 FUND_DIFF 工单 |
| 交易网关 | `internal/gateway/gateway.go` | 交易组装→签名→广播→状态机追踪（BROADCASTED→CONFIRMED→FINAL/FAILED/PENDING_TIMEOUT）；按 bizType 注册业务回调（多回调按序执行，recover 保护）；pending 超时扫描置 PENDING_TIMEOUT 并触发回调 |
| 资金台账 | `internal/service/ledger.go` | 分户台账（行锁 SELECT FOR UPDATE）；**流水只插不改**（每笔记录 pre/post balance、唯一流水号）；冲红 RED_ROLLBACK（原流水符号取反，冻结类恢复 frozen、余额类恢复 total，禁止冲红再冲红）；Credit/Debit/Freeze/Unfreeze/DebitFrozen；余额快照 upsert；用户负债汇总（对账用） |
| 风控中心 | `internal/service/risk.go` | 地址黑名单（幂等添加/查询/拦截）；提现限额校验（单笔限额→超限转人工风控初审；单日累计限额） |
| 对账中心 | `internal/service/check.go` | 三维度对账：CEX_WALLET（链上热钱包 vs 用户负债和）、STABLE_SPECIAL（链上专户 vs 台账专户）、RWA（链上 totalSupply vs 台账份额）；结果 EQUAL/SIDE_ACCOUNT/AMOUNT_NOT_MATCH；不平自动生成 FUND_DIFF 工单，**禁止自动调账** |
| 工单系统 | `internal/service/workorder.go` | 差异/告警工单全生命周期：创建→处理(PENDING→PROCESSING)→提交复核→复核完结，全程 appendNote 留痕 |

### 2.2 CEX 充提业务域

| 功能 | 实现说明 |
|---|---|
| 充值入账 | 链上 Transfer(to=热钱包) 事件 → 黑名单拦截（落工单）→ external_user_id 匹配用户账户（失败落 FUND_DIFF 工单）→ 建 WAIT_CONFIRM 单 → 确认数达阈值事务内入账置 SUCCESS；回滚后事件重打包可重新激活（ROLLBACK→WAIT_CONFIRM） |
| 提现申请 | 地址校验→黑名单拦截→限额校验→事务内[建单→冻结余额]→大额转 RISK_AUDIT / 小额直入 ACCOUNT_AUDIT（流水带 biz_id，禁止先记后补） |
| 提现审批流 | 风控初审（过→ACCOUNT_AUDIT；拒→解冻+FAILED）→ 会计复核（过→BROADCASTING+网关广播；拒→解冻+FAILED） |
| 提现终态 | 链上 CONFIRMED→扣冻结+SUCCESS；FAILED→自动解冻+FAILED+工单；PENDING_TIMEOUT→保持冻结+工单，支持**人工取消**（解冻+FAILED）与**人工重广播** |
| 状态机守卫 | `model.CanWithdrawTransit` 白名单流转表，非法状态变更一律拒绝 |

### 2.3 RWA 凭证业务域

| 功能 | 实现说明 |
|---|---|
| 资产登记 | 类型校验（BOND/REAL_ESTATE/ACCOUNT_RECEIVABLE）→ DRAFT 登记单 |
| 资产风控审核 | 过→RISK_PASS；拒→保持 DRAFT + 工单 |
| 凭证发行 | 资产须 RISK_PASS；已有 MINT_SUCCESS 禁止重复发行；生成 tokenID → 网关 SubmitMintNFT；链上确认→台账记 RWA_NFT 归属（receiver 匹配用户账户，无主挂 RWA 专户+工单）置 MINT_SUCCESS；失败→MINT_FAIL+工单可重发 |
| 赎回兑付 | 链上 ownerOf 校验持有权→赎回金额=资产估值→风控审核→通过后自动创建稳定币结算单（RWA_REDEEM，关联 stable_settle_id）→结算链上成功→赎回单 TRANSFER_SUCCESS→网关 SubmitBurnNFT→burn 确认→台账扣减 RWA_NFT 结清 |

### 2.4 稳定币结算业务域

| 功能 | 实现说明 |
|---|---|
| 结算单 | 赎回联动创建（biz_type=RWA_REDEEM，其他业务可 OTHER）；会计+风控双签审核（通过→冻结结算专户+AUDIT_PASS→网关 SubmitERC20Transfer；拒绝→CHAIN_FAIL） |
| 链上终态 | CONFIRMED→DebitFrozen(SETTLE_PAY)+CHAIN_SUCCESS；FAILED→解冻+CHAIN_FAIL；超时→工单人工决策 |

### 2.5 REST API（BasePath /api/v1，JWT Bearer，统一返回体 {code,msg,data}）

**权限矩阵**：OPERATOR=业务录入；RISK=审核/名单；ACCOUNTANT=资金复核/对账/工单；ADMIN=全量；登录即可=查询类。

| 分组 | 接口（方法 路径 → 角色） |
|---|---|
| 认证 | POST /login（公开） |
| 黑名单 | POST /sys/blacklist/add（RISK）；GET /sys/blacklist/list |
| CEX充提 | POST /withdraw/apply（OP）；GET /withdraw/list、/withdraw/:id；POST /withdraw/:id/cancel、/withdraw/:id/rebroadcast（会计）；GET /recharge/list、/recharge/:id；POST /audit/withdraw/:id/risk（风控）、/audit/withdraw/:id/fund（会计） |
| RWA | POST /rwa/asset/create（OP）；GET /rwa/asset/list；POST /rwa/asset/:id/audit（风控）；POST /rwa/issue/create（OP）；GET /rwa/issue/list；POST /rwa/redeem/apply（OP）；GET /rwa/redeem/list；POST /rwa/redeem/:id/audit（风控） |
| 稳定币 | GET /stable/settle/list；POST /audit/stable/:id（会计+风控双签） |
| 台账对账工单 | GET /account/balance/:account_id、/account/list、/flow/list；POST /check/manual（会计）；GET /check/list；GET /workorder/list；PUT /workorder/:id/handle、/workorder/:id/review（会计） |
| 系统配置 | GET /config/chain/sync-point；PUT /config/chain/sync-point（ADMIN，人工回拨位点） |
| 演示辅助 | POST /demo/deposit、/demo/reorg、/demo/fail-next-tx（仅 mock 驱动，端到端演示链异常场景） |

### 2.6 定时任务（robfig/cron 秒级）

| 任务 | 周期 | 说明 |
|---|---|---|
| pending 超时扫描 | 每分钟 | BROADCASTED 超阈值→PENDING_TIMEOUT+业务回调+工单 |
| 余额快照 | 每日 00:10 | 全账户余额快照 upsert（对账基线） |
| 全量对账 | 每日 01:30 | 三维度 RunAll，不平自动工单 |
| 链同步 | 常驻轮询 | 索引器 Run（断点续跑） |

### 2.7 数据库与金融级约束

- 18 张表严格对齐设计文档 DDL：金额 NUMERIC(65,18)；`available_balance` 生成列；(tx_hash,log_index) 唯一幂等；流水表业务索引齐备
- **资金流水 DB 级防篡改**：init.sql 内 PL/pgSQL 触发器拦截 t_fund_flow 的 UPDATE/DELETE（应用层只插 + DB 兜底双保险）
- 种子数据：4 角色 4 用户（admin/operator/accountant/risk，密码 123456）、演示用户账户（10000/5000 USDC）、稳定币专户 100000、黑名单示例、同步位点；mock 链同步热钱包/专户基线余额保证初始平账

### 2.8 双链驱动（可插拔）

| 驱动 | 说明 |
|---|---|
| mock（默认） | 内存模拟链：自动/手动出块、模拟充值、**RequestReorg 链重组**、FailNextTx 交易失败注入、SeedBalance 基线；零依赖跑通全流程 |
| eth | go-ethereum ethclient 真实 RPC（Sepolia）：FilterLogs/Receipt 轮询/CallContract 查余额与 NFT/EIP-155 签名广播；配置 operator_private_key 即可切换 |

---

## 三、测试用例

### 3.1 测试环境（无需本机安装数据库）

- `internal/testutil`：基于 embedded-postgres（PG 16.9）自动下载、起库、每用例独立数据库（CREATE/DROP WITH FORCE），装配与 main.go 完全一致的服务图；MockChain autoMine=0 确定性出块
- 支持 `TEST_DATABASE_DSN` 指向外部 PG（共享库模式自动重置表结构）
- Windows 适配：Locale("C")+Encoding("UTF8")（规避中文 GBK 区域 initdb 崩溃）；钉 PG16（PG18 Windows 二进制有缺陷）

### 3.2 纯逻辑单元测试（无需数据库，4 包全过）

| 文件 | 用例 | 验证点 |
|---|---|---|
| `chain/types_test.go` | TestParseTransfer | ERC20 Transfer 事件 topics/data 正确解出 from/to/value |
| | TestParseTransferInvalid | topics 不足/为空返回 false |
| | TestTopicToAddress | 地址→topic→地址往返一致 |
| | TestTopicToAddressStandardTopic | 兼容真实链 66 字符标准 topic |
| `model/cex_test.go` | TestCanWithdrawTransit | 12 条合法流转全部放行；7 条非法流转（跳级、终态回退）全部拒绝 |
| `pkg/u/util_test.go` | TestGenOrderNoUniqueness | 2000 并发生成单号全局唯一、前缀正确 |
| | TestGenFlowNoUniqueness | 2000 并发生成流水号全局唯一 |
| | TestValidAddress | 合法/非法地址（长度、前缀、非hex）判定 |
| | TestNormalizeAddress | 大小写/空格归一化 |
| `service/pure_test.go` | TestCompareBalance | 平账/单边账/金额不符/精度无关 判定 |
| | TestToRawAmount | 业务金额→链上最小单位（6 位精度，含小数与精度边界） |

### 3.3 集成测试（internal/inttest，六大测试要点全过）

逐条对齐《接口与表设计》第三部分「测试要点」：

**① TestPoint1_ChainRollbackRedReverse — 链回滚场景**
充值 500 入账成功后模拟链分叉回滚（丢弃区块 2~4），一轮同步后校验 7 项：
- 余额回退 10500→10000；订单置 ROLLBACK
- 生成 RED_ROLLBACK 冲红流水：金额 -500、post_balance=10000、关联原 tx_hash
- BLOCK_ROLLBACK 工单 = 2（逐单 + 汇总）；链事件置 ROLLBACK
- 同步位点复位后重新追平最新高度，且不重复消费已回滚事件
- 冲红流水再次冲红被拒绝（金融规则）

**② TestPoint2_EventIdempotent — 事件幂等**
同 txHash+logIndex 双路重推：场景A 复位同步位点由索引器重新拉取（模拟 RPC 重推）；场景B 业务层 OnDepositEvent 直推。校验：订单/链事件/入账流水均仅 1 条，余额不重复记账。

**③ TestPoint3_ConcurrentWithdrawNoOverspend — 提现并发**
余额 5000，20 goroutine 并发各申请 500。校验：恰好 10 成功/10 被拒（拒绝原因为可用余额不足）；total=5000、frozen=5000（冻结耗尽且**绝不超提**，行锁串行化）；失败事务回滚不留单；10 条 FREEZE 流水。

**④ TestPoint4_ReconciliationMismatchWorkOrder — 对账异常**
先验证三维度基线全 EQUAL、零工单；篡改台账 -1000 构造链-账差异后对账。校验：结果 AMOUNT_NOT_MATCH 且链=15000/账=14000 留痕；自动生成 FUND_DIFF 工单；**余额未被系统自动调整**、无新增流水（禁止自动调账）。

**⑤ TestPoint5_FundFlowIntegrity — 资金流水校验**
完整链路（充值 500 → 提现 300 上链确认）后校验 5 项：
- 4 条流水（SEED/充值/冻结/提现）类型与顺序正确，每笔操作必有流水
- pre/post 链式连续：pre[i]==post[i-1]，首条 pre=0；余额类 post=pre+amount，冻结类 post=pre
- 流水号唯一；末条 post == 当前台账 total（重放一致）
- 提现链上事件金额/地址校验通过，无误报差异工单
- 历史流水 UPDATE 被 DB 触发器拦截（"只允许插入"）

**⑥ TestPoint6_PendingTimeoutFrozenAndCancel — 交易 pending 超时**
提现 500 广播后模拟长时间未打包，触发超时扫描。校验：广播记录与提现单均变 PENDING_TIMEOUT；自动生成 WITHDRAW_FAIL 告警工单；资金**保持冻结**（人工决策前不动）；人工撤销后解冻（UNFREEZE 流水）、单据 FAILED、余额完整。

### 3.4 测试驱动发现并修复的缺陷（测试价值佐证）

| # | 缺陷 | 修复 |
|---|---|---|
| 1 | 台账流水 post_balance 误记为变动前余额，审计链断裂 | insertFlow 显式计算 post 总额（余额类/冻结类分别处理） |
| 2 | Mock 链块哈希 73 字符超出 varchar(66)，事件入库失败 | genHash 修正为标准 66 字符 |
| 3 | GenFlowNo 纳秒时间戳并发碰撞（实测复现重复） | 改毫秒时间戳 + 4 字节 crypto/rand |
| 4 | 地址 topic 零填充错位导致还原丢首字符 | 计算填充至恰好 64 位 hex + 取末 40 位解析 |

---

## 四、运行与验证

```bash
# 全量测试（vet + 纯逻辑单测 + 六大集成测试）
make test
# 或分别执行
go test ./internal/chain/ ./internal/model/ ./internal/pkg/u/ ./internal/service/ -count=1
go test ./internal/inttest/ -v -count=1 -timeout 9m

# 启动服务（默认 mock 链 :8080）
go run ./cmd/server
# 登录获取 JWT：admin / 123456（另有 operator / accountant / risk）
```

切换真实链：`config.yaml` 中 `chain.driver: eth` + `rpc_url`（Sepolia）+ `operator_private_key`。
