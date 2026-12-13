# Web3 Asset Platform — Open-Source Web3 Asset Middleware

> **Positioning**: an open-source, off-chain middleware platform for Web3 businesses — it does not develop on-chain contracts; it integrates with public chains via RPC and listens to on-chain events.
> **Core value**: one reusable platform foundation — chain event indexing, transaction gateway, fund ledger, risk control, reconciliation, and work orders — with pluggable business modules built on top of it.
> **Built-in demo businesses**: CEX deposit/withdrawal ledger, RWA (real-world asset) certificates, and stablecoin settlement — reference implementations showing how any similar business plugs into the same foundation.
> **Tech stack**: Go + Gin + Gorm + PostgreSQL + Redis + Cron + go-ethereum

```mermaid
flowchart LR
    subgraph Chain["Public EVM Chain"]
        EVT["ERC20 / ERC721 events"]
    end
    subgraph Platform["Web3 Asset Platform (off-chain)"]
        IDX["Indexer<br/>block sync · reorg detection<br/>idempotent ingestion"]
        GW["Transaction Gateway<br/>sign · broadcast · state machine"]
        LED["Fund Ledger<br/>append-only · freezing · reversal"]
        RISK["Risk Control<br/>blacklist · limits"]
        REC["Reconciliation<br/>chain vs ledger"]
        WO["Work Orders<br/>diffs · audit trail"]
        BIZ["Business Modules<br/>CEX · RWA · Settlement"]
    end
    EVT -- "logs / receipts" --> IDX
    IDX -- "registered handlers" --> BIZ
    BIZ --> LED
    BIZ --> RISK
    BIZ -- "submit txs" --> GW
    GW -- "broadcast" --> Chain
    REC --> WO
```

## 1. Project Positioning and Boundaries

Web3 Asset Platform is off-chain infrastructure sitting between **public chains** and **business systems**: upward, it provides unified bookkeeping, risk control, reconciliation, and error handling for all kinds of asset and fund businesses; downward, it encapsulates the complexity of chain interaction (block synchronization, event parsing, transaction broadcasting, status tracking, reorg resilience).

Business boundary statement:

1. No stablecoin issuance/minting — only platform-side accounting, settlement, and reconciliation of stablecoins (USDC/USDT, etc.);
2. This system is a **business and fund ledger system**, not an on-chain contract — it only calls third-party public chain contracts (standard ERC20/ERC721 interfaces);
3. Full coverage of both happy paths and failure handling (chain reorgs, duplicate events, transaction timeouts, reconciliation gaps, etc.) — not a minimal demo;
4. Not bound to any specific business shape — any "on-chain asset + off-chain ledger" business (tokenization, custody, settlement, distribution, ...) can be built quickly on the foundation.

## Quick Start

### Requirements

- Go 1.22+
- Node.js 18+ (only needed for the local-chain end-to-end demo)
- **No PostgreSQL / Redis installation required**: an embedded PostgreSQL runs in-process (auto schema init), and caching falls back to an in-process store

### Option 1: One-Command Run (Mock Chain)

```bash
# set chain.driver to "mock" in config.yaml, then:
go run ./cmd/server
# server at http://127.0.0.1:8080, built-in demo account admin/123456
```

### Option 2: Local Real-EVM End-to-End Demo (Repository Default)

The default `config.yaml` points to a local Hardhat chain (chainId 31337). **Note: accounts and private keys in the config are Hardhat's public development defaults — for local demos only. Never use them with real assets.**

```bash
# 1. start the local chain (instant mining)
cd localchain && npm install && npx hardhat node

# 2. compile demo contracts (new terminal, inside localchain/)
node compile.js

# 3. deploy contracts and fill addresses into config.yaml (repo root)
#    Hardhat account #0 private key (deployer): 0xac0974bec39a17e36ba4a6b4d238ff944bacb478cbed5efcae784d7bf4f2ff80
$env:OPERATOR_KEY="0xac0974..."; $env:RPC_URL="http://127.0.0.1:8545"; go run ./cmd/deploy deploy
#    put the printed USDC / NFT addresses into config.yaml → chain.contracts

# 4. start the platform (embedded PG + real chain indexing)
go run ./cmd/server

# 5. simulate user behavior (inside localchain/)
node userops.js who              # list demo accounts
node userops.js recharge 500     # user transfers to the hot wallet = deposit
node userops.js mine 5           # mine blocks to advance confirmations (deposit auto-posted at 3 confirmations)
```

### Run Tests

```bash
go test ./...
# integration tests ship their own embedded PostgreSQL (binary auto-downloaded on first run)
```

### API Quick Examples

```bash
POST /api/v1/login                       # {"username":"admin","password":"123456"} → token
POST /api/v1/check/manual                # {"check_type":"CEX_WALLET"} trigger reconciliation
GET  /api/v1/recharge/list               # deposit order list
GET  /api/v1/account/balance/1           # account balances
```

Full API and schema documentation: [docs/api-and-schema.md](docs/api-and-schema.md) · architecture design: [docs/architecture.md](docs/architecture.md).

## 2. Design Principles

1. **The chain is the single source of truth**: all business ledgers ultimately defer to on-chain data; the platform guarantees eventual consistency between off-chain books and the chain;
2. **Financial-grade immutability**: fund flows are insert-only; all corrections go through reversal entries (red-letter accounting), keeping the audit trail complete;
3. **Idempotent event consumption**: (TxHash, LogIndex) is the global idempotency key — no matter how many times an event is redelivered, it is accounted for exactly once;
4. **Errors become tickets**: every discrepancy that automation cannot resolve (reconciliation gaps, amount mismatches, chain reorgs) becomes a work order for human review — the system never auto-adjusts balances;
5. **Pluggable businesses**: the foundation knows nothing about specific business semantics — new businesses register event handlers, transaction callbacks, and reconciliation dimensions without touching foundation code.

## 3. Core Platform Capabilities

> The foundation is the heart of this project. All business modules (including the built-in demos) depend on this single set of services.

### 3.1 Chain Event Indexing

1. Subscribes to on-chain contract events: ERC20 Transfer (stablecoins/tokens) and ERC721 Transfer (NFT certificates), extensible to other standards;
2. Range-based block polling with persisted sync points — resumes after restart without missing blocks or double-consuming;
3. Configurable confirmation threshold (e.g., deposits post only after N confirmations);
4. Chain reorg / block rollback detection: compares stored block hashes against the current chain, identifies the affected range automatically, and triggers business reversals plus a ticket;
5. Idempotency: events are stored under a (TxHash, LogIndex) unique constraint — duplicates are dropped automatically;
6. Events are dispatched to registered business handlers by contract address + topic; the indexer itself is business-agnostic.

### 3.2 Transaction Gateway

1. Unified transaction assembly, signing, and broadcasting — businesses only submit "biz type + biz order ID + target address + amount/tokenID";
2. Full lifecycle state machine: Broadcasted → Confirmed → Final / Failed / Timeout-pending-review, with persistent state that survives restarts;
3. Per-business-type status callbacks: confirmed, failed, and timed-out states notify the business layer (posting, unfreezing, alerting);
4. Long-pending transactions: periodic timeout scanning raises alerts and supports both manual rebroadcast and cancellation;
5. On-chain execution failures (revert / out of gas): immediate business callback — user funds are unfrozen automatically.

### 3.3 Fund Ledger

1. Account model: user accounts + platform internal accounts + business-specific accounts (customizable per business), multi-asset isolated bookkeeping;
2. Ledger flows: every fund movement produces a unique flow number recording before/after balances, the business order, and the tx hash — insert-only, updates and deletes blocked by database triggers;
3. Reversal mechanism: errors and chain reorgs are corrected via offsetting reversal flows; original flows are preserved forever, keeping the audit chain intact;
4. Fund locks: freeze/unfreeze semantics — withdrawals pre-freeze before final deduction, eliminating concurrent over-withdrawal;
5. Balance snapshots: daily scheduled snapshots of all accounts serve as the reconciliation and audit baseline.

### 3.4 Risk Control

1. Address blacklist/whitelist: deposits/withdrawals involving blacklisted addresses are blocked immediately and generate a ticket;
2. Limit checks: per-transaction and per-day cumulative limits — exceeding them routes to manual approval;
3. Extensible rules: address risk tags, large-transaction alerts, etc.

### 3.5 Reconciliation Center

1. Scheduled and on-demand reconciliation;
2. Data sources: real on-chain data (balances/total supply) vs. platform ledger aggregates;
3. Reconciliation dimensions are registered per business (built-in: custody wallet, business special account, asset certificate supply); results classify as matched / one-sided / amount-mismatch;
4. Mismatches automatically produce fund-diff work orders for human review and reversal — the system never auto-adjusts.

### 3.6 Work Orders

1. Ticket types: fund differences, withdrawal failures, block rollbacks, business exceptions — extensible;
2. Ticket states: Pending → In Progress → Under Review → Closed;
3. Full traceability: operator, timestamp, and handling notes on every action.

## 4. Built-in Demo Business Modules

> The following three business domains are reference implementations of the foundation, demonstrating how different businesses build on the same base. New asset or settlement businesses can follow the same pattern.

### 4.1 Demo 1: CEX On-Chain Deposit/Withdrawal Ledger

> Scenario: user asset deposits and withdrawals for exchange-type platforms, with the chain as the single source of asset truth.

**Core orders**: deposit order, withdrawal request, on-chain transaction receipt, deposit/withdrawal diff ticket.

**Deposits (passive inflow)**: user transfers to the platform hot wallet → indexer captures the Transfer event → blacklist/contract validation → waits for confirmation threshold → ledger posting; a later chain reorg automatically reverses the posting and raises a ticket.

**Withdrawals (active outflow)**: user request → balance/limit/blacklist checks → pre-freeze (fund lock) → large amounts go through risk review + accountant review → transaction gateway broadcasts → confirmed success deducts the frozen funds; on-chain failure auto-unfreezes; timeouts go to manual rebroadcast or cancellation.

**Business rules**: every fund movement writes a flow; withdrawals freeze before deducting; a transaction hash is processed exactly once.

### 4.2 Demo 2: RWA (Real-World Asset) Certificates

> Scenario: on-chain certification of real-world assets (bonds, real estate, receivables...); an ERC721 certificate represents asset ownership, redemption settles in stablecoin.

**Core orders**: asset registration, certificate issuance, redemption application, redemption exception ticket.

**Registration & issuance**: operations registers asset info (type, valuation, maturity, legal document hash) → risk review → issuance order created, gateway mints the certificate → on-chain confirmation updates ledger ownership; a failed mint creates a retryable ticket.

**Redemption**: holder applies → on-chain ownership check → risk review → stablecoin settlement order → settlement confirmed on chain → certificate burned → ledger closed; any failure produces a ticket for manual handling.

**Business rules**: legal documents never go on chain (hash only); one asset maps to exactly one certificate; redemption uses the business special account.

### 4.3 Demo 3: Stablecoin Settlement & Reserve Reconciliation

> Scenario: generic stablecoin (USDC/USDT) settlement and reconciliation for RWA redemption, internal transfers, etc.

**Core orders**: settlement order, posting flow, reserve reconciliation diff ticket.

**Flow**: business triggers a settlement order → accountant/risk approval → gateway performs the ERC20 transfer → indexer captures the Transfer event and validates (parties, amount, business linkage) → ledger updates the special account → order closed.

**Daily reserve reconciliation**: real on-chain special-account balance vs. ledger balance; mismatches auto-produce diff tickets for human review.

**Business rules**: stablecoin special accounts are isolated; reconciliation gaps always require human review — no auto-adjustment.

## 5. Extending the Platform (Adding a New Business)

New business modules never modify foundation code. Integration steps:

1. **Consume chain events**: register contract addresses and event handlers with the indexer, receive standardized Transfer/custom events;
2. **Submit chain transactions**: call the transaction gateway, register CONFIRMED/FAILED/TIMEOUT callbacks to post and unfreeze;
3. **Bookkeeping**: post/deduct/freeze/unfreeze/reverse through the ledger — audit flows are written automatically;
4. **Risk control**: reuse blacklist and limit checks; business-specific rules live in the business layer;
5. **Reconciliation**: register the business's on-chain data source and ledger aggregation with the reconciliation center;
6. **Error handling**: all discrepancies and alerts flow through the work order system, keeping the full audit trail.

## 6. Roles and Permissions

| Role | Scope |
| ---- | ---- |
| Platform Operator | Creates business orders (asset registration, certificate issuance, withdrawal requests...), views orders; cannot adjust funds |
| Fund Accountant | Runs reconciliation, handles diff tickets, reviews ledger, approves adjustments; cannot modify risk blacklists |
| Risk Officer | Maintains address blacklists, configures risk thresholds, reviews large deposits/withdrawals/redemptions; cannot change ledger balances directly |
| System Administrator | RBAC management, system parameters (confirmation thresholds, RPC endpoints); not involved in business approvals |

## 7. Unified Exception Scenario Checklist

1. Duplicate event delivery: tx-hash idempotency drops duplicates — no double posting;
2. Transaction pending too long: timeout alert, human decision to rebroadcast or cancel;
3. Chain fork / block rollback: detects that confirmed blocks were rolled back, auto-reverses ledger entries, raises a ticket;
4. On-chain amount ≠ business order amount: posting rejected, diff ticket raised;
5. Unstable RPC endpoints: retry with exponential backoff + circuit breaker, protecting data integrity;
6. Risk interception: blacklisted-address transactions are blocked and never booked;
7. Withdrawal frozen but on-chain tx failed: user funds auto-unfrozen, failure ticket raised;
8. One-sided reconciliation: record exists on chain but not in the ledger (or vice versa) — all go to tickets.

## 8. Non-Functional Requirements

1. Auditable: all business operations, fund movements, and ticket actions are logged and immutable;
2. Eventual consistency: on-chain data is the trusted source; the platform converges to it, tolerating short delays;
3. Configurable: confirmation thresholds, risk limits, RPC endpoints — hot-reloadable via admin API without code changes;
4. Observable: business alerts (large transactions, reconciliation gaps, RPC failures) with webhook delivery.

## 9. Explicitly Out of Scope

1. No Solidity smart contract development — only existing public chain contracts are called;
2. No KYC/identity verification module (interface reserved, not implemented);
3. No end-user trading frontend — admin console and service APIs only;
4. No OTC or order-book matching engine;
5. No third-party stablecoin reserve audit integration (internal reconciliation only).

## License

[MIT](LICENSE)
