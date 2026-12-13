# Web3 Asset Business Middleware Platform \- Technical Architecture Design Document (Full Version: 4A Architecture \+ Key & Difficult Problem Solutions)

## Document Overview

- **Document positioning**: The project's final technical implementation document, which can directly serve as the development basis, the architecture interview defense material, and the official GitHub Wiki documentation

- **Project form**: A pure off-chain Go backend middleware platform; no Solidity contracts are developed, and on-chain capabilities are integrated through the Ethereum Sepolia testnet

- **Business coverage**: Three major business domains — CEX deposit/withdrawal ledger, RWA asset certificate management, and stablecoin settlement & reconciliation

- **Architecture standard**: Strictly follows the **4A architecture views** (the architect's standard four views) \+ dedicated technical solutions for key and difficult problems

- **Tech stack**: Go \+ Gin \+ Gorm \+ PostgreSQL \+ Redis \+ cron jobs \+ Ethereum RPC

---

## 1. Overall Architecture Overview

### 1\.1 Core Architecture Design Philosophy

Adopts a **"shared-infrastructure middleware platform \+ pluggable business modules"** architecture. Chain interaction, reconciliation, idempotency, and fault-tolerance capabilities are reused globally, while the three business domains on top remain independently decoupled, conforming to enterprise-grade Web3 financial middleware platform design standards.

Core design principles:

1. **On-chain data as the single source of truth**: All business ledgers ultimately defer to on-chain data, and the off-chain system guarantees eventual consistency

2. **Financial-grade immutability**: All fund flow records are append-only, and corrections are made exclusively through reversal (red-letter) entries

3. **Idempotent event consumption**: Global idempotency based on TxHash eliminates duplicate bookkeeping

4. **Observable and traceable failures**: All anomalies generate work orders and leave full end-to-end logs

### 1\.2 Overall Tech Stack List

- Core language: Go 1\.22

- Web framework: Gin

- ORM: Gorm

- Database: PostgreSQL (core business data, flows, ledgers)

- Cache: Redis (idempotent dedup, state caching, limit-based risk control)

- Chain interaction SDK: go\-ethereum (ethclient) official native library

- Scheduled jobs: Cron (block syncing, daily reconciliation)

- Logging: Zap structured logging

- Deployment: Single-service modular monolith (suitable for hands-on practice \+ interviews; clean and organized structure)

---

## 2. Standard 4A Architecture Views (Core Architect Interview Content)

### 2\.1 Business Architecture

The business architecture describes the system capability boundaries, business domain decomposition, and role-based processes.

**Four shared infrastructure capabilities (globally reused)**

1. Chain event indexing service: block listening, event decoding, chain reorg detection, checkpoint resume, idempotent dedup

2. Transaction gateway service: on-chain transaction assembly, signing, broadcasting, state machine tracking, failure retry

3. Fund ledger service: per-account ledgers, aggregate ledger, reversal flows, balance snapshots

4. Risk control \& reconciliation \& work order service: blacklists/whitelists, limit-based risk control, automatic reconciliation, discrepancy work order workflow

**Three pluggable business domains**

1. CEX deposit/withdrawal domain: user deposit crediting, withdrawal approval, fund freezing, proof of reserves

2. RWA certificate domain: asset registration, certificate minting, share ledger, stablecoin redemption & dividends

3. Stablecoin settlement & reconciliation domain: business settlement, on-chain balance comparison, reserve gap alerting

**System roles**: platform operations, fund accountant, risk specialist, system administrator

### 2\.2 Application Architecture

Layered application architecture, fully decoupled, conforming to backend engineering standards:

1. **Access layer**: API endpoints, parameter validation, permission interception, request rate limiting

2. **Business service layer**: services for the three business domains, work order service, approval flow service

3. **Middleware platform foundation layer**: chain indexing service, transaction gateway, ledger center, reconciliation center, risk control center

4. **Data persistence layer**: database CRUD, transaction control, flow archiving

5. **External dependency layer**: ETH RPC nodes, blockchain network

### 2\.3 Data Architecture

Core data models fall into five categories, all with financial-grade design:

1. **User & permission data**: user information, KYC status, role permissions, blacklists/whitelists

2. **Raw on-chain data**: block heights, transaction hashes, event logs, sync positions

3. **Fund ledger data**: per-user account balances, fund flows, reversal records, daily snapshots

4. **Business document data**: deposit orders, withdrawal orders, RWA registration orders, settlement orders, redemption orders

5. **Work order & reconciliation data**: discrepancy work orders, reconciliation records, adjustment records, alert logs

**Core data rules**:

- All fund changes are **insert-only: no modification, no deletion**

- Erroneous data is always offset with **reversal entries**, guaranteeing audit traceability

- **On-chain data is the final data baseline**

### 2\.4 Technology Architecture

Overall technology layering:

1. **Infrastructure layer**: Ethereum RPC nodes, PostgreSQL, Redis, system scheduled jobs

2. **Core capability layer**: chain interaction SDK, idempotency component, state machine component, reconciliation component, risk control component

3. **Business service layer**: CEX service, RWA service, stablecoin settlement service, work order service

4. **Gateway access layer**: HTTP endpoints, permission checks, unified responses, exception capturing

---

## 3. Detailed Technical Design of Core Modules

### 3\.1 Block Indexer Module (the system's most critical foundation)

**Core functions**: block polling, event parsing, resumable syncing, chain reorg detection, idempotent dedup

**Technical solution**:

- Uses **range-based polling**: records the highest synced block height and resumes from lastBlock\+1 on each run, supporting checkpoint resume

- Listens to ERC20/ERC721 standard events and ABI-decodes them into structured data

- Maintains **snapshots of the most recent N blocks** to detect chain fork rollbacks

- Caches TxHash in Redis for global idempotency, guaranteeing the same transaction is never booked twice

**Chain rollback handling logic**:

1. Current chain height detected below the synced height → block rollback confirmed

2. Scan business records already credited within the rollback range

3. Batch-generate reversal flows and roll back user balances

4. Automatically generate a [block rollback discrepancy] work order

### 3\.2 Transaction Gateway Module

**Core capabilities**: transaction assembly, signing, broadcasting, full life-cycle state machine management

**Transaction state machine design**:

pending (broadcast) → confirmed (included in a block) → finalConfirmed (final and irreversible)

**Exception handling**:

- Transaction out of gas / contract error: the business layer automatically unfreezes the frozen balance and marks the document as failed

- Long-time pending timeout: alert \+ manual rebroadcast/cancel

- RPC failure: retry mechanism \+ circuit-breaker degradation to avoid cascading failures

### 3\.3 Fund Ledger Module (Financial Core)

**Account model**: user asset accounts, platform hot wallet account, RWA asset dedicated account, stablecoin settlement dedicated account

**Flow design**:

- Every change generates a unique flow number

- Records the pre-change balance, post-change balance, TxHash, and the related document ID

- Wrong entries never modify the original flow; a new reverse reversal flow is added to offset it

### 3\.4 Unified Reconciliation Engine Module

**Reconciliation dimensions**:

1. CEX custodial wallet: total on-chain balance VS the sum of user liabilities

2. RWA assets: on-chain certificate holdings VS ledger shares

3. Stablecoin dedicated account: on-chain balance VS the business settlement ledger

**Reconciliation results**: matched, one-sided entry, amount mismatch. Any mismatch automatically generates a discrepancy work order; the system is forbidden from adjusting accounts automatically.

---

## 4. Project Key & Difficult Problems and Dedicated Technical Solutions (Core Interview Highlights)

### Difficulty 1: Ledger data inconsistency caused by chain reorg / block rollback

**Problem**: Short-range block forks can roll back already-credited transactions on chain. Ordinary demos do not handle this at all, which would directly corrupt funds in production.

**Technical solution**:

1. The system maintains a sliding-window block height cache to track the latest irreversible block

2. For transactions below the final confirmation height, validity is continuously monitored

3. Once a rollback is detected, ledger reversal entries, balance rollback, and work order records are triggered automatically

4. The business layer implements an **eventual consistency model**

**Interview highlight**: Highlights the biggest difference between traditional web businesses and Web3 businesses by solving the problem of unstable chain consensus.

### Difficulty 2: Duplicate on-chain event delivery and asynchronous out-of-order processing causing duplicate bookkeeping

**Problem**: RPC nodes often re-push events and deliver blocks out of order; consuming them directly causes double crediting.

**Technical solution**:

1. Globally unique idempotency key: TxHash \+ LogIndex

2. Redis caches consumed events with a very long TTL

3. Duplicate events are dropped directly and never enter business logic

4. Blocks are consumed in height order, solving the out-of-order problem

### Difficulty 3: Withdrawal concurrency safety and fund overspending

**Problem**: A user submits multiple withdrawals at the same time; concurrent balance deduction leads to overdraft.

**Technical solution**:

1. DB transaction row locks \+ a business-level pre-deduction freeze mechanism

2. A withdrawal freezes the balance first; on-chain success then performs the formal deduction

3. Transaction failure automatically unfreezes, guaranteeing absolute fund safety

### Difficulty 4: Long-pending on-chain transactions with unknown status

**Problem**: Node congestion keeps transactions unmined for a long time and business states get stuck.

**Technical solution**:

1. Transaction state machine timeout mechanism with a customizable timeout threshold

2. Scheduled jobs scan pending transactions and re-query on-chain status

3. Timeout triggers an alert and supports two manual strategies: rebroadcast or cancel

### Difficulty 5: Locating and fixing on-chain/off-chain reconciliation inconsistencies

**Problem**: Many asynchronous links and many exception scenarios make one-sided entries highly likely.

**Technical solution**:

1. Dual mechanisms: daily full reconciliation \+ real-time incremental reconciliation

2. Distinguish discrepancy types: present on chain but missing in the ledger, present in the ledger but missing on chain, and amount mismatch

3. All discrepancies are forced into work orders with manual review and reversal-based adjustments, fully audited end to end

### Difficulty 6: RWA compliance whitelist and certificate transfer permission control

**Problem**: RWA assets must remain compliant and controllable; holding and transferring by non-whitelisted users is forbidden.

**Technical solution**:

1. The business layer maintains asset whitelist relations

2. Certificate transfers pre-check both parties' whitelist permissions

3. Non-compliant on-chain events are intercepted and compliance alert work orders are generated

---

## 5. System Fault Tolerance and High Availability Design

1. **RPC exception tolerance**: retry strategy and circuit breaker; node failures never affect database data consistency

2. **Service restart tolerance**: the indexer resumes from its checkpoint; restarts lose no data and never double-book

3. **Fund safety tolerance**: all fund changes are transactional, freeze mechanisms are in place, and reversal entries are traceable

4. **Observable alerting**: reconciliation anomalies, chain rollback, transaction timeouts, and RPC exceptions all trigger alerts

---

## 6. Core Architecture Highlights (Interview Talking Points)

1. **Middleware platform reuse design**: one set of chain indexing, transaction gateway, and reconciliation engine supports the three businesses — CEX, RWA, and stablecoin — demonstrating architecture reuse and decoupling capability

2. **Financial-grade data design**: append-only flows, reversal-based correction, balance snapshots, and work order auditing, benchmarked against the fund system standards of top-tier exchanges

3. **Solves Web3-specific challenges**: chain reorg rollback, event idempotency, asynchronous out-of-order delivery, and transaction pending timeout — clearly beyond ordinary CRUD projects

4. **Broad domain coverage**: covers CEX funds, RWA institutional business, and off-chain reconciliation & settlement simultaneously, fitting the vast majority of Web3 Go backend positions

---

## 7. Explicitly Out of Scope (Complexity Control)

- No Solidity contracts are developed; only existing testnet contracts are invoked

- No token-swap matching engine, no real KYC integration, no frontend development

- No real bank integration; reserve funds use simulated business bookkeeping

> (Note: part of the content was generated by Doubao Work AI)
