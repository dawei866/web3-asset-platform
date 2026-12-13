# Web3 Asset Business Middleware Platform | Technical Architecture Supplement

> Purpose: ready to use directly for Go development, unit testing, and API integration
> Prerequisites: the BRD (business requirements document) and the 4A architecture design document
> Contents: (1) complete field design of the database tables; (2) RESTful API design document (OpenAPI semantics)
> Constraints: PostgreSQL, snake_case field naming, logical deletion, monetary fields use `numeric(65,18)` to avoid floating-point precision loss; UPDATE of historical fund flow records is forbidden.

---

## Part 1: Database Table Schema Design

> Notes:
> 1. All amounts use `NUMERIC(65,18)` — a blockchain big-number scenario where float/double is strictly avoided;
> 2. `is_deleted boolean default false` for logical deletion; business flow tables do not use logical deletion;
> 3. create_time and update_time uniformly use timestamp with time zone;
> 4. The combination of tx_hash and log_index forms a unique index for event idempotency;
> 5. All business documents carry status enums, stored as strings in the database.

### 1. Permission & Role Module

#### t_sys_role (Role Table)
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

#### t_sys_user (Admin Users)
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

#### t_address_blacklist (Address Blacklist)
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

### 2. Chain-Level Sync Tables (Indexer Core)

#### t_chain_sync_point (Block Sync Position, Checkpoint Resume)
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

#### t_chain_event_raw (Raw On-Chain Event Log, Idempotent Dedup)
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

#### t_chain_broadcast_tx (Broadcast Transaction State Machine)
```sql
CREATE TABLE t_chain_broadcast_tx (
    id BIGSERIAL PRIMARY KEY,
    biz_type VARCHAR(32) NOT NULL, -- CEX_WITHDRAW,RWA_MINT,RWA_BURN,STABLE_TRANSFER
    biz_id BIGINT NOT NULL, -- related business document id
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

### 3. Fund Ledger Core Tables (Financial Core)

#### t_account (User & Dedicated Accounts)
```sql
CREATE TABLE t_account (
    id BIGSERIAL PRIMARY KEY,
    account_type VARCHAR(32) NOT NULL, --USER /PLATFORM_HOT /RWA_SPECIAL /STABLE_COIN_SPECIAL
    external_user_id VARCHAR(64), -- user-side id; null allowed for dedicated accounts
    memo VARCHAR(256),
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now()
);
```

#### t_account_balance (Account Asset Balance)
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

#### t_fund_flow (Fund Flow, Insert-Only, No update/delete)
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

#### t_account_snapshot (Daily Balance Snapshot, Used for Reconciliation)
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

### 4. CEX Deposit/Withdrawal Business Documents

#### t_recharge_order (User Deposit Order)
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

#### t_withdraw_order (User Withdrawal Application)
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
    chain_tx_id BIGINT, -- references t_chain_broadcast_tx.id
    fail_reason TEXT,
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now()
);
```

---

### 5. RWA Module Documents

#### t_rwa_asset (RWA Asset Registration Order)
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

#### t_rwa_token_issue (RWA Certificate Issuance Order)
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

#### t_rwa_redeem_apply (RWA Redemption/Payout Application)
```sql
CREATE TABLE t_rwa_redeem_apply (
    id BIGSERIAL PRIMARY KEY,
    apply_no VARCHAR(64) NOT NULL UNIQUE,
    rwa_asset_id BIGINT NOT NULL,
    token_id NUMERIC(78) NOT NULL,
    receiver_address VARCHAR(42) NOT NULL,
    redeem_amount NUMERIC(65,18) NOT NULL, -- stablecoin payout amount
    status VARCHAR(32) NOT NULL, --WAIT_AUDIT /AUDIT_PASS /TRANSFER_SUCCESS /TRANSFER_FAIL
    stable_settle_id BIGINT, -- references the stablecoin settlement order id
    operator_audit BIGINT,
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now()
);
```

---

### 6. Stablecoin Settlement Documents

#### t_stablecoin_settle_order (Stablecoin Settlement Application)
```sql
CREATE TABLE t_stablecoin_settle_order (
    id BIGSERIAL PRIMARY KEY,
    settle_no VARCHAR(64) NOT NULL UNIQUE,
    biz_type VARCHAR(32) NOT NULL, --RWA_REDEEM, OTHER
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

### 7. Reconciliation & Work Order System

#### t_check_record (Reconciliation Execution Record)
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

#### t_work_order (Unified Work Order Table)
```sql
CREATE TABLE t_work_order (
    id BIGSERIAL PRIMARY KEY,
    order_no VARCHAR(64) NOT NULL UNIQUE,
    work_type VARCHAR(64) NOT NULL, --FUND_DIFF, WITHDRAW_FAIL, BLOCK_ROLLBACK, RWA_REDEEM_FAIL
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

## Part 2: API Design Document (REST API)

> Base conventions:
> - BasePath: `/api/v1`
> - Authentication: header `Authorization: Bearer {jwt}`
> - Unified response body
```json
{
  "code":int,
  "msg":"string",
  "data":object|null
}
```
> - Pagination input: `page_num int, page_size int`; response returns `total int, list []`

### 1. Account & Permission

1. POST `/api/v1/login` admin login
```
req:{"username":"","password":""}
resp:{"token":"","role_code":""}
```

2. GET `/api/v1/sys/blacklist/list` query the blacklist
3. POST `/api/v1/sys/blacklist/add` add a blacklisted address

### 2. CEX Deposit/Withdrawal APIs

1. POST `/api/v1/withdraw/apply` create a withdrawal application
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

2. GET `/api/v1/withdraw/list` withdrawal order list (paginated)
3. GET `/api/v1/withdraw/{id}` withdrawal order detail

4. GET `/api/v1/recharge/list` deposit order list

5. POST `/api/v1/audit/withdraw/{id}/risk` risk review of withdrawal
```
req:{ "pass":true,"remark":"" }
```
6. POST `/api/v1/audit/withdraw/{id}/fund` accountant re-check of withdrawal

### 3. RWA Asset APIs

1. POST `/api/v1/rwa/asset/create` create an RWA asset registration
```
req:{
  "asset_kind":"BOND",
  "asset_name":"Government Bond Mock Asset A",
  "valuation":"50000",
  "expire_time":"2028‑10‑01T00:00:00Z",
  "legal_file_hash":"0x..."
}
resp:{"asset_no":"RWA2026xxx"}
```
2. GET `/api/v1/rwa/asset/list` asset list
3. POST `/api/v1/rwa/asset/{id}/audit` risk review of asset registration

4. POST `/api/v1/rwa/issue/create` initiate RWA certificate mint issuance
```
req:{
  "rwa_asset_id":1,
  "chain_id":11155111,
  "receiver_address":"0x..."
}
```

5. POST `/api/v1/rwa/redeem/apply` redemption/payout application
```
req:{
  "rwa_asset_id":1,
  "token_id":10001,
  "receiver_address":"0x..."
}
```
6. GET `/api/v1/rwa/redeem/list` redemption application list

### 4. Stablecoin Settlement APIs

1. GET `/api/v1/stable/settle/list` settlement order list
2. POST `/api/v1/audit/stable/{id}` settlement order approval

### 5. Ledger, Reconciliation & Work Order APIs

1. GET `/api/v1/account/balance/{account_id}` query account balance
2. POST `/api/v1/check/manual` manually trigger one reconciliation
```
req:{"check_type":"STABLE_SPECIAL"}
resp:{"check_no":"CHK2026xxx","check_result":"EQUAL"}
```
3. GET `/api/v1/check/list` reconciliation record list

4. GET `/api/v1/workorder/list` work order paginated query
5. PUT `/api/v1/workorder/{id}/handle` handle a work order
```
req:{"status":"PROCESSING","note":"xxx"}
```
6. PUT `/api/v1/workorder/{id}/review` complete the work order review

### 6. System Configuration APIs

1. GET `/api/v1/config/chain/sync-point` view the block sync position
2. PUT `/api/v1/config/chain/sync-point` reset the sync position (ops endpoint)

---

## Part 3: Testing Key Points (for QA Engineers)

1. **Chain rollback scenario test**: simulate a rollback and verify that reversal flows are generated, work orders are created, and balances are rolled back
2. **Event idempotency test**: re-push the same tx_hash+log_index; duplicate bookkeeping must not occur
3. **Withdrawal concurrency test**: multiple concurrent withdrawals from the same account; verify the freeze mechanism and that overdraft never happens
4. **Reconciliation anomaly case**: create a chain-vs-ledger inconsistency; verify a work order is generated automatically, and **automatic account adjustment is forbidden**
5. **Fund flow validation**: every fund operation must insert a record into t_fund_flow; historical records are immutable
6. **Transaction pending timeout**: when a transaction stays unmined for a long time — document status change, alerting, and balance unfreeze logic

---

If needed, the next step can produce:
Option A: the Go project directory structure (to scaffold the project directly)
Option B: resume project description text (tailored for job hunting)
Option C: export the tables and APIs above as a complete OpenAPI 3 YAML file.
