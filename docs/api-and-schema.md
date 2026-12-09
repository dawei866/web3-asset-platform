# Web3资产业务中台｜技术架构补充文档
> 文档用途：可直接用于Go代码开发、单元测试、接口联调
> 前置依赖：BRD业务需求文档、4A架构设计文档
> 本文包含：①数据库表完整字段设计 ②RESTful API接口设计文档（OpenAPI语义）
> 约束：PostgreSQL，字段命名下划线，逻辑删除，资金字段使用`numeric(65,18)`，避免浮点数精度丢失；所有资金流水禁止UPDATE历史记录。

---

## 第一部分：数据库表结构设计
> 说明：
> 1. 金额全部使用`NUMERIC(65,18)`，区块链大数场景，杜绝float/double；
> 2. `is_deleted boolean default false`逻辑删除，业务流水表不做逻辑删除；
> 3. create_time、update_time 统一timestamp with time zone；
> 4. tx_hash、log_index组合做唯一索引，用于事件幂等；
> 5. 业务单据全部有状态枚举，数据库存字符串。

### 1.权限&角色模块
#### t_sys_role 角色表
```sql
CREATE TABLE t_sys_role (
    id BIGSERIAL PRIMARY KEY,
    role_code VARCHAR(64) NOT NULL UNIQUE,
    role_name VARCHAR(64) NOT NULL,
    description VARCHAR(256),
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    is_deleted BOOLEAN DEFAULT false
);
```

#### t_sys_user 后台用户
```sql
CREATE TABLE t_sys_user (
    id BIGSERIAL PRIMARY KEY,
    username VARCHAR(64) NOT NULL UNIQUE,
    password_hash VARCHAR(128) NOT NULL,
    real_name VARCHAR(64),
    role_code VARCHAR(64) NOT NULL,
    enable BOOLEAN DEFAULT true,
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    is_deleted BOOLEAN DEFAULT false
);
```

#### t_address_blacklist 地址黑名单
```sql
CREATE TABLE t_address_blacklist (
    id BIGSERIAL PRIMARY KEY,
    chain_id INT NOT NULL,
    address VARCHAR(42) NOT NULL,
    remark VARCHAR(256),
    operator_id BIGINT NOT NULL,
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE(chain_id, address)
);
```

---

### 2.链底层同步相关表（索引器核心）
#### t_chain_sync_point 区块同步位点，断点续跑
```sql
CREATE TABLE t_chain_sync_point (
    id BIGSERIAL PRIMARY KEY,
    chain_id INT NOT NULL,
    contract_address VARCHAR(42) NOT NULL,
    last_synced_block BIGINT NOT NULL DEFAULT 0,
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE(chain_id, contract_address)
);
```

#### t_chain_event_raw 链原始事件日志（幂等去重）
```sql
CREATE TABLE t_chain_event_raw (
    id BIGSERIAL PRIMARY KEY,
    chain_id INT NOT NULL,
    block_number BIGINT NOT NULL,
    block_hash VARCHAR(66) NOT NULL,
    tx_hash VARCHAR(66) NOT NULL,
    log_index INT NOT NULL,
    contract_address VARCHAR(42) NOT NULL,
    topic0 VARCHAR(66),
    event_data TEXT NOT NULL,
    status VARCHAR(32) NOT NULL, -- PENDING / PROCESSED / DISCARDED / ROLLBACK
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE(tx_hash, log_index)
);
CREATE INDEX idx_chain_event_block ON t_chain_event_raw(chain_id,block_number);
```

#### t_chain_broadcast_tx 链广播交易状态机
```sql
CREATE TABLE t_chain_broadcast_tx (
    id BIGSERIAL PRIMARY KEY,
    biz_type VARCHAR(32) NOT NULL, -- CEX_WITHDRAW,RWA_MINT,RWA_BURN,STABLE_TRANSFER
    biz_id BIGINT NOT NULL, --关联业务单据id
    chain_id INT NOT NULL,
    from_address VARCHAR(42) NOT NULL,
    to_address VARCHAR(42) NOT NULL,
    nonce BIGINT,
    gas_limit BIGINT,
    gas_price NUMERIC(65,0),
    tx_hash VARCHAR(66),
    tx_status VARCHAR(32) NOT NULL, -- BROADCASTED / CONFIRMED / FINAL / FAILED / PENDING_TIMEOUT
    raw_input TEXT,
    error_msg TEXT,
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_biz_ref ON t_chain_broadcast_tx(biz_type,biz_id);
CREATE INDEX idx_txhash ON t_chain_broadcast_tx(tx_hash);
```

---

###3.资金台账核心表（金融核心）
#### t_account 用户&专户账户
```sql
CREATE TABLE t_account (
    id BIGSERIAL PRIMARY KEY,
    account_type VARCHAR(32) NOT NULL, --USER /PLATFORM_HOT /RWA_SPECIAL /STABLE_COIN_SPECIAL
    external_user_id VARCHAR(64), --用户侧id，专户可为null
    memo VARCHAR(256),
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now()
);
```

#### t_account_balance 账户资产余额
```sql
CREATE TABLE t_account_balance (
    id BIGSERIAL PRIMARY KEY,
    account_id BIGINT NOT NULL,
    asset_symbol VARCHAR(32) NOT NULL, --USDC,ETH,RWA_NFT
    total_balance NUMERIC(65,18) NOT NULL DEFAULT 0,
    frozen_balance NUMERIC(65,18) NOT NULL DEFAULT 0,
    available_balance NUMERIC(65,18) GENERATED ALWAYS AS (total_balance - frozen_balance) STORED,
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE(account_id, asset_symbol)
);
```

#### t_fund_flow 资金流水，只插入，禁止update/delete
```sql
CREATE TABLE t_fund_flow (
    id BIGSERIAL PRIMARY KEY,
    flow_no VARCHAR(64) NOT NULL UNIQUE,
    account_id BIGINT NOT NULL,
    asset_symbol VARCHAR(32) NOT NULL,
    flow_type VARCHAR(32) NOT NULL, --RECHARGE,WITHDRAW,FREEZE,UNFREEZE,RED_ROLLBACK,SETTLE_PAY
    amount NUMERIC(65,18) NOT NULL,
    pre_balance NUMERIC(65,18) NOT NULL,
    post_balance NUMERIC(65,18) NOT NULL,
    biz_type VARCHAR(32) NOT NULL,
    biz_id BIGINT NOT NULL,
    tx_hash VARCHAR(66),
    remark VARCHAR(512),
    create_time TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_flow_biz ON t_fund_flow(biz_type,biz_id);
CREATE INDEX idx_flow_account ON t_fund_flow(account_id,asset_symbol);
```

#### t_account_snapshot 每日余额快照，对账使用
```sql
CREATE TABLE t_account_snapshot (
    id BIGSERIAL PRIMARY KEY,
    snapshot_date DATE NOT NULL,
    account_id BIGINT NOT NULL,
    asset_symbol VARCHAR(32) NOT NULL,
    total_balance NUMERIC(65,18) NOT NULL,
    frozen_balance NUMERIC(65,18) NOT NULL,
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE(snapshot_date,account_id,asset_symbol)
);
```

---

###4. CEX充提业务单据
#### t_recharge_order 用户充值订单
```sql
CREATE TABLE t_recharge_order (
    id BIGSERIAL PRIMARY KEY,
    order_no VARCHAR(64) NOT NULL UNIQUE,
    chain_id INT NOT NULL,
    tx_hash VARCHAR(66) NOT NULL,
    log_index INT NOT NULL,
    from_address VARCHAR(42) NOT NULL,
    contract_address VARCHAR(42) NOT NULL,
    asset_symbol VARCHAR(32) NOT NULL,
    amount NUMERIC(65,18) NOT NULL,
    target_account_id BIGINT NOT NULL,
    confirm_threshold INT NOT NULL,
    current_confirm INT NOT NULL DEFAULT 0,
    order_status VARCHAR(32) NOT NULL, --WAIT_CONFIRM /SUCCESS /ROLLBACK
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE(tx_hash,log_index)
);
```

#### t_withdraw_order 用户提现申请单
```sql
CREATE TABLE t_withdraw_order (
    id BIGSERIAL PRIMARY KEY,
    order_no VARCHAR(64) NOT NULL UNIQUE,
    chain_id INT NOT NULL,
    account_id BIGINT NOT NULL,
    asset_symbol VARCHAR(32) NOT NULL,
    amount NUMERIC(65,18) NOT NULL,
    target_address VARCHAR(42) NOT NULL,
    order_status VARCHAR(32) NOT NULL, --DRAFT /RISK_AUDIT /ACCOUNT_AUDIT /BROADCASTING /SUCCESS /FAILED /PENDING_TIMEOUT
    risk_audit_operator BIGINT,
    fund_audit_operator BIGINT,
    chain_tx_id BIGINT, --关联t_chain_broadcast_tx.id
    fail_reason TEXT,
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now()
);
```

---

###5.RWA模块单据
#### t_rwa_asset RWA资产登记单
```sql
CREATE TABLE t_rwa_asset (
    id BIGSERIAL PRIMARY KEY,
    asset_no VARCHAR(64) NOT NULL UNIQUE,
    asset_kind VARCHAR(64) NOT NULL, --BOND /REAL_ESTATE /ACCOUNT_RECEIVABLE
    asset_name VARCHAR(128) NOT NULL,
    valuation NUMERIC(65,18) NOT NULL,
    expire_time TIMESTAMPTZ,
    legal_file_hash VARCHAR(66),
    description TEXT,
    status VARCHAR(32) NOT NULL, --DRAFT /RISK_PASS
    operator_id BIGINT NOT NULL,
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now()
);
```

#### t_rwa_token_issue RWA凭证发行单
```sql
CREATE TABLE t_rwa_token_issue (
    id BIGSERIAL PRIMARY KEY,
    issue_no VARCHAR(64) NOT NULL UNIQUE,
    rwa_asset_id BIGINT NOT NULL,
    chain_id INT NOT NULL,
    token_id NUMERIC(78), --ERC721 tokenId
    receiver_address VARCHAR(42),
    status VARCHAR(32) NOT NULL, --WAIT_MINT /MINT_SUCCESS /MINT_FAIL
    chain_tx_id BIGINT,
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now()
);
```

#### t_rwa_redeem_apply RWA赎回兑付申请
```sql
CREATE TABLE t_rwa_redeem_apply (
    id BIGSERIAL PRIMARY KEY,
    apply_no VARCHAR(64) NOT NULL UNIQUE,
    rwa_asset_id BIGINT NOT NULL,
    token_id NUMERIC(78) NOT NULL,
    receiver_address VARCHAR(42) NOT NULL,
    redeem_amount NUMERIC(65,18) NOT NULL, --稳定币兑付金额
    status VARCHAR(32) NOT NULL, --WAIT_AUDIT /AUDIT_PASS /TRANSFER_SUCCESS /TRANSFER_FAIL
    stable_settle_id BIGINT, --关联稳定币结算单id
    operator_audit BIGINT,
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now()
);
```

---

###6.稳定币结算单据
#### t_stablecoin_settle_order 稳定币结算申请单
```sql
CREATE TABLE t_stablecoin_settle_order (
    id BIGSERIAL PRIMARY KEY,
    settle_no VARCHAR(64) NOT NULL UNIQUE,
    biz_type VARCHAR(32) NOT NULL, --RWA_REDEEM、OTHER
    biz_id BIGINT NOT NULL,
    chain_id INT NOT NULL,
    asset_symbol VARCHAR(32) NOT NULL,
    amount NUMERIC(65,18) NOT NULL,
    receiver_address VARCHAR(42) NOT NULL,
    status VARCHAR(32) NOT NULL, --WAIT_AUDIT /AUDIT_PASS /CHAIN_SUCCESS /CHAIN_FAIL
    audit_operator BIGINT,
    chain_tx_id BIGINT,
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now()
);
```

---

###7.对账&工单系统
#### t_check_record 对账执行记录
```sql
CREATE TABLE t_check_record (
    id BIGSERIAL PRIMARY KEY,
    check_no VARCHAR(64) NOT NULL UNIQUE,
    check_type VARCHAR(32) NOT NULL, --CEX_WALLET,RWA,STABLE_SPECIAL
    check_time TIMESTAMPTZ NOT NULL,
    chain_balance NUMERIC(65,18),
    ledger_balance NUMERIC(65,18),
    check_result VARCHAR(32) NOT NULL, --EQUAL /SIDE_ACCOUNT /AMOUNT_NOT_MATCH
    create_time TIMESTAMPTZ NOT NULL DEFAULT now()
);
```

#### t_work_order 统一工单表
```sql
CREATE TABLE t_work_order (
    id BIGSERIAL PRIMARY KEY,
    order_no VARCHAR(64) NOT NULL UNIQUE,
    work_type VARCHAR(64) NOT NULL, --FUND_DIFF、WITHDRAW_FAIL、BLOCK_ROLLBACK、RWA_REDEEM_FAIL
    biz_type VARCHAR(32),
    biz_id BIGINT,
    description TEXT NOT NULL,
    status VARCHAR(32) NOT NULL, --PENDING /PROCESSING /REVIEW /FINISHED
    create_operator BIGINT NOT NULL,
    handle_operator BIGINT,
    review_operator BIGINT,
    handle_note TEXT,
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now()
);
```

---

##第二部分：接口设计文档（REST API）
> 基础约定：
> - BasePath: `/api/v1`
> - 认证：Header `Authorization: Bearer {jwt}`
> - 统一返回体
```json
{
  "code":int,
  "msg":"string",
  "data":object|null
}
```
> - 分页入参：`page_num int,page_size int`；返回`total int,list []`

### 一、账号权限相关
1. POST `/api/v1/login` 后台登录
```
req:{"username":"","password":""}
resp:{"token":"","role_code":""}
```

2. GET `/api/v1/sys/blacklist/list` 查询黑名单
3. POST `/api/v1/sys/blacklist/add` 添加黑名单地址

###二、CEX充提接口
1.POST `/api/v1/withdraw/apply` 创建提现申请
```
req:{
  "account_id":1,
  "chain_id":11155111,
  "asset_symbol":"USDC",
  "amount":"100.00",
  "target_address":"0x..."
}
resp:{"order_no":"WO2026xxxx"}
```

2.GET `/api/v1/withdraw/list` 提现单列表（分页）
3.GET `/api/v1/withdraw/{id}` 提现单详情

4.GET `/api/v1/recharge/list`充值订单列表

5.POST `/api/v1/audit/withdraw/{id}/risk`风控审核提现
```
req:{ "pass":true,"remark":"" }
```
6.POST `/api/v1/audit/withdraw/{id}/fund`会计复核提现

###三、RWA资产接口
1.POST `/api/v1/rwa/asset/create` 创建RWA资产登记
```
req:{
  "asset_kind":"BOND",
  "asset_name":"国债模拟资产A",
  "valuation":"50000",
  "expire_time":"2028‑10‑01T00:00:00Z",
  "legal_file_hash":"0x..."
}
resp:{"asset_no":"RWA2026xxx"}
```
2.GET `/api/v1/rwa/asset/list`资产列表
3.POST `/api/v1/rwa/asset/{id}/audit`风控审核资产登记

4.POST `/api/v1/rwa/issue/create`发起RWA凭证mint发行
```
req:{
  "rwa_asset_id":1,
  "chain_id":11155111,
  "receiver_address":"0x..."
}
```

5.POST `/api/v1/rwa/redeem/apply`赎回兑付申请
```
req:{
  "rwa_asset_id":1,
  "token_id":10001,
  "receiver_address":"0x..."
}
```
6.GET `/api/v1/rwa/redeem/list`兑付申请列表

###四、稳定币结算接口
1.GET `/api/v1/stable/settle/list`结算单列表
2.POST `/api/v1/audit/stable/{id}`结算单审批

###五、台账&对账&工单接口
1.GET `/api/v1/account/balance/{account_id}` 查询账户余额
2.POST `/api/v1/check/manual`手动触发一次对账
```
req:{"check_type":"STABLE_SPECIAL"}
resp:{"check_no":"CHK2026xxx","check_result":"EQUAL"}
```
3.GET `/api/v1/check/list`对账记录列表

4.GET `/api/v1/workorder/list`工单分页查询
5.PUT `/api/v1/workorder/{id}/handle`工单处理
```
req:{"status":"PROCESSING","note":"xxx"}
```
6.PUT `/api/v1/workorder/{id}/review`工单复核完成

###六、系统配置接口
1.GET `/api/v1/config/chain/sync-point`查看区块同步位点
2.PUT `/api/v1/config/chain/sync-point`重置同步位点（运维接口）

---

##第三部分：测试要点（给测试人员）
1. **链回滚场景测试**：构造回滚，校验生成冲红流水、生成工单，余额回退
2. **事件幂等测试**：重复推送同一个tx_hash+log_index，不能重复记账
3. **提现并发测试**：同一账户并发多笔提现，校验冻结机制，不会超提
4. **对账异常用例**：构造链‑台账不一致，校验自动生成工单，**禁止自动调账**
5. **资金流水校验**：所有资金操作，t_fund_flow必须插入记录，历史记录不可修改
6. **交易pending超时**：长时间不上链，单据状态变更，告警，余额解冻逻辑

---

如果你需要，下一步可以输出：
选项A：Go项目目录工程结构（直接建项目）
选项B：简历项目描述文本（适配求职）
选项C：把以上表、接口导出完整OpenAPI3 yaml文件内容。