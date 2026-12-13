-- =============================================================
-- Web3 Asset Business Middleware Platform database initialization script (idempotent, re-runnable)
-- Consistent with the API & Schema Design document: PostgreSQL
-- Amount fields uniformly use NUMERIC(65,18); UPDATE/DELETE of fund flows is forbidden
-- =============================================================

-- 1. Permission & role module
CREATE TABLE IF NOT EXISTS t_sys_role (
    id BIGSERIAL PRIMARY KEY,
    role_code VARCHAR(64) NOT NULL UNIQUE,
    role_name VARCHAR(64) NOT NULL,
    description VARCHAR(256),
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    is_deleted BOOLEAN DEFAULT false
);

CREATE TABLE IF NOT EXISTS t_sys_user (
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

CREATE TABLE IF NOT EXISTS t_address_blacklist (
    id BIGSERIAL PRIMARY KEY,
    chain_id INT NOT NULL,
    address VARCHAR(42) NOT NULL,
    risk_tag VARCHAR(32) NOT NULL DEFAULT 'BLACK', -- BLACK/FREEZE/WATCH
    remark VARCHAR(256),
    operator_id BIGINT NOT NULL,
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE(chain_id, address)
);

-- 2. Chain-level sync tables (indexer core)
CREATE TABLE IF NOT EXISTS t_chain_sync_point (
    id BIGSERIAL PRIMARY KEY,
    chain_id INT NOT NULL,
    contract_address VARCHAR(42) NOT NULL,
    last_synced_block BIGINT NOT NULL DEFAULT 0,
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE(chain_id, contract_address)
);

CREATE TABLE IF NOT EXISTS t_chain_event_raw (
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
CREATE INDEX IF NOT EXISTS idx_chain_event_block ON t_chain_event_raw(chain_id,block_number);

CREATE TABLE IF NOT EXISTS t_chain_broadcast_tx (
    id BIGSERIAL PRIMARY KEY,
    biz_type VARCHAR(32) NOT NULL, -- CEX_WITHDRAW,RWA_MINT,RWA_BURN,STABLE_TRANSFER
    biz_id BIGINT NOT NULL,        -- Related business document id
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
CREATE INDEX IF NOT EXISTS idx_biz_ref ON t_chain_broadcast_tx(biz_type,biz_id);
CREATE INDEX IF NOT EXISTS idx_txhash ON t_chain_broadcast_tx(tx_hash);

-- 3. Fund ledger core tables (financial core)
CREATE TABLE IF NOT EXISTS t_account (
    id BIGSERIAL PRIMARY KEY,
    account_type VARCHAR(32) NOT NULL, -- USER / PLATFORM_HOT / RWA_SPECIAL / STABLE_COIN_SPECIAL
    external_user_id VARCHAR(64),      -- User-side id (also serves as the user deposit address in demo mode)
    memo VARCHAR(256),
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS t_account_balance (
    id BIGSERIAL PRIMARY KEY,
    account_id BIGINT NOT NULL,
    asset_symbol VARCHAR(32) NOT NULL, -- USDC,ETH,RWA_NFT
    total_balance NUMERIC(65,18) NOT NULL DEFAULT 0,
    frozen_balance NUMERIC(65,18) NOT NULL DEFAULT 0,
    available_balance NUMERIC(65,18) GENERATED ALWAYS AS (total_balance - frozen_balance) STORED,
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE(account_id, asset_symbol)
);

-- Fund flows: insert-only, no update/delete (enforced by the application layer + audit)
CREATE TABLE IF NOT EXISTS t_fund_flow (
    id BIGSERIAL PRIMARY KEY,
    flow_no VARCHAR(64) NOT NULL UNIQUE,
    account_id BIGINT NOT NULL,
    asset_symbol VARCHAR(32) NOT NULL,
    flow_type VARCHAR(32) NOT NULL, -- RECHARGE,WITHDRAW,FREEZE,UNFREEZE,RED_ROLLBACK,SETTLE_PAY,RWA_MINT,RWA_BURN
    amount NUMERIC(65,18) NOT NULL,
    pre_balance NUMERIC(65,18) NOT NULL,
    post_balance NUMERIC(65,18) NOT NULL,
    biz_type VARCHAR(32) NOT NULL,
    biz_id BIGINT NOT NULL,
    tx_hash VARCHAR(66),
    remark VARCHAR(512),
    create_time TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_flow_biz ON t_fund_flow(biz_type,biz_id);
CREATE INDEX IF NOT EXISTS idx_flow_account ON t_fund_flow(account_id,asset_symbol);

CREATE TABLE IF NOT EXISTS t_account_snapshot (
    id BIGSERIAL PRIMARY KEY,
    snapshot_date DATE NOT NULL,
    account_id BIGINT NOT NULL,
    asset_symbol VARCHAR(32) NOT NULL,
    total_balance NUMERIC(65,18) NOT NULL,
    frozen_balance NUMERIC(65,18) NOT NULL,
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE(snapshot_date,account_id,asset_symbol)
);

-- 4. CEX deposit/withdrawal business documents
CREATE TABLE IF NOT EXISTS t_recharge_order (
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
    order_status VARCHAR(32) NOT NULL, -- WAIT_CONFIRM /SUCCESS /ROLLBACK
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE(tx_hash,log_index)
);

CREATE TABLE IF NOT EXISTS t_withdraw_order (
    id BIGSERIAL PRIMARY KEY,
    order_no VARCHAR(64) NOT NULL UNIQUE,
    chain_id INT NOT NULL,
    account_id BIGINT NOT NULL,
    asset_symbol VARCHAR(32) NOT NULL,
    amount NUMERIC(65,18) NOT NULL,
    target_address VARCHAR(42) NOT NULL,
    order_status VARCHAR(32) NOT NULL, -- DRAFT /RISK_AUDIT /ACCOUNT_AUDIT /BROADCASTING /SUCCESS /FAILED /PENDING_TIMEOUT
    risk_audit_operator BIGINT,
    fund_audit_operator BIGINT,
    chain_tx_id BIGINT,          -- References t_chain_broadcast_tx.id
    fail_reason TEXT,
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 5. RWA module documents
CREATE TABLE IF NOT EXISTS t_rwa_asset (
    id BIGSERIAL PRIMARY KEY,
    asset_no VARCHAR(64) NOT NULL UNIQUE,
    asset_kind VARCHAR(64) NOT NULL, -- BOND /REAL_ESTATE /ACCOUNT_RECEIVABLE
    asset_name VARCHAR(128) NOT NULL,
    valuation NUMERIC(65,18) NOT NULL,
    expire_time TIMESTAMPTZ,
    legal_file_hash VARCHAR(66),
    description TEXT,
    status VARCHAR(32) NOT NULL, -- DRAFT /RISK_PASS
    operator_id BIGINT NOT NULL,
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS t_rwa_token_issue (
    id BIGSERIAL PRIMARY KEY,
    issue_no VARCHAR(64) NOT NULL UNIQUE,
    rwa_asset_id BIGINT NOT NULL,
    chain_id INT NOT NULL,
    token_id NUMERIC(78),        -- ERC721 tokenId
    receiver_address VARCHAR(42),
    status VARCHAR(32) NOT NULL, -- WAIT_MINT /MINT_SUCCESS /MINT_FAIL
    chain_tx_id BIGINT,
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS t_rwa_redeem_apply (
    id BIGSERIAL PRIMARY KEY,
    apply_no VARCHAR(64) NOT NULL UNIQUE,
    rwa_asset_id BIGINT NOT NULL,
    token_id NUMERIC(78) NOT NULL,
    receiver_address VARCHAR(42) NOT NULL,
    redeem_amount NUMERIC(65,18) NOT NULL, -- Stablecoin payout amount
    status VARCHAR(32) NOT NULL, -- WAIT_AUDIT /AUDIT_PASS /TRANSFER_SUCCESS /TRANSFER_FAIL
    stable_settle_id BIGINT,     -- References the stablecoin settlement order id
    operator_audit BIGINT,
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 6. Stablecoin settlement documents
CREATE TABLE IF NOT EXISTS t_stablecoin_settle_order (
    id BIGSERIAL PRIMARY KEY,
    settle_no VARCHAR(64) NOT NULL UNIQUE,
    biz_type VARCHAR(32) NOT NULL, -- RWA_REDEEM, OTHER
    biz_id BIGINT NOT NULL,
    chain_id INT NOT NULL,
    asset_symbol VARCHAR(32) NOT NULL,
    amount NUMERIC(65,18) NOT NULL,
    receiver_address VARCHAR(42) NOT NULL,
    status VARCHAR(32) NOT NULL, -- WAIT_AUDIT /AUDIT_PASS /CHAIN_SUCCESS /CHAIN_FAIL
    audit_operator BIGINT,
    chain_tx_id BIGINT,
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 7. Reconciliation & work order system
CREATE TABLE IF NOT EXISTS t_check_record (
    id BIGSERIAL PRIMARY KEY,
    check_no VARCHAR(64) NOT NULL UNIQUE,
    check_type VARCHAR(32) NOT NULL, -- CEX_WALLET,RWA,STABLE_SPECIAL
    check_time TIMESTAMPTZ NOT NULL,
    chain_balance NUMERIC(65,18),
    ledger_balance NUMERIC(65,18),
    check_result VARCHAR(32) NOT NULL, -- EQUAL / SIDE_ACCOUNT / AMOUNT_NOT_MATCH
    create_time TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS t_work_order (
    id BIGSERIAL PRIMARY KEY,
    order_no VARCHAR(64) NOT NULL UNIQUE,
    work_type VARCHAR(64) NOT NULL, -- FUND_DIFF, WITHDRAW_FAIL, BLOCK_ROLLBACK, RWA_REDEEM_FAIL
    biz_type VARCHAR(32),
    biz_id BIGINT,
    description TEXT NOT NULL,
    status VARCHAR(32) NOT NULL, -- PENDING /PROCESSING /REVIEW /FINISHED
    create_operator BIGINT NOT NULL,
    handle_operator BIGINT,
    review_operator BIGINT,
    handle_note TEXT,
    create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_wo_status ON t_work_order(status);
CREATE INDEX IF NOT EXISTS idx_withdraw_status ON t_withdraw_order(order_status);
CREATE INDEX IF NOT EXISTS idx_recharge_status ON t_recharge_order(order_status);

-- 8. System dynamic configuration (hot-reloadable via the admin backend: confirmation thresholds, risk limits, etc.)
CREATE TABLE IF NOT EXISTS t_sys_config (
    id BIGSERIAL PRIMARY KEY,
    config_key VARCHAR(64) NOT NULL UNIQUE,
    config_value TEXT NOT NULL,
    remark VARCHAR(256),
    update_time TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Backward-compatible upgrade for existing databases (idempotent): add the risk tag column to the blacklist table
ALTER TABLE t_address_blacklist ADD COLUMN IF NOT EXISTS risk_tag VARCHAR(32) NOT NULL DEFAULT 'BLACK';

-- =============================================================
-- Financial-grade hard constraint: fund flows accept inserts only; UPDATE / DELETE is forbidden at the DB layer
-- (Application-layer insert-only + database trigger fallback, double protection for audit requirements)
-- =============================================================
CREATE OR REPLACE FUNCTION forbid_fund_flow_change() RETURNS trigger AS $$
BEGIN
    RAISE EXCEPTION 't_fund_flow is insert-only: modification/deletion of historical flows is forbidden (flow_no=%)', OLD.flow_no;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trg_fund_flow_immutable ON t_fund_flow;
CREATE TRIGGER trg_fund_flow_immutable
    BEFORE UPDATE OR DELETE ON t_fund_flow
    FOR EACH ROW EXECUTE FUNCTION forbid_fund_flow_change();
