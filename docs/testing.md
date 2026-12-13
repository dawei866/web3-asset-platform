# Web3 Asset Business Middleware Platform — Feature Implementation & Test Case Document

> Corresponding code: `asset-platform/` (Go 1.22 / Gin / Gorm / PostgreSQL / go-ethereum / Cron)
> Specification sources: the Requirements Document, Technical Architecture Design, and API & Schema Design documents
> Architecture pattern: shared-infrastructure middleware platform + pluggable business modules (4A architecture), single-service modular monolith
> Status: `go build` / `go vet` all pass, **all test cases pass** (pure-logic unit tests + six major integration tests)

---

## 1. Project Structure Overview

```
asset-platform/
├── cmd/server/main.go        # Assembly entry: config → DB → chain client → service injection → callback registration → seed → indexer → cron → HTTP
├── config.yaml               # Runtime configuration (mock/eth driver, thresholds, limits, seed switch)
├── scripts/init.sql          # DDL for 18 tables + DB-level anti-tamper trigger for fund flows
├── internal/
│   ├── config/               # YAML config + default-value fallbacks
│   ├── model/                # Gorm models for the 18 tables + state machine constants + withdrawal transition guard
│   ├── database/             # Gorm connection + idempotent table creation (splitSQL supports $$ dollar-quoting)
│   ├── chain/                # Chain interaction abstraction: Client interface + MockChain (in-memory simulated chain) + EthClient (real RPC)
│   ├── indexer/              # Chain event indexer: polling / parsing / idempotency / checkpoint resume / rollback detection
│   ├── gateway/              # Transaction gateway: assembly / broadcast / state machine tracking / timeout scanning / business callbacks
│   ├── service/              # Ledger / risk control / work orders / deposit / withdrawal / RWA / stablecoin settlement / reconciliation / login / seed
│   ├── api/                  # All HTTP handlers
│   ├── router/               # Route registration + RBAC permission matrix
│   ├── middleware/           # JWT authentication + role interception + user context
│   ├── cron/                 # Scheduled jobs (timeout scan / daily snapshot / daily full reconciliation)
│   ├── pkg/                  # e error codes / resp unified response body / jwtx / u utilities
│   ├── testutil/             # Integration test infrastructure (embedded PG + service assembly graph)
│   └── inttest/              # Six major integration test cases
├── Makefile                  # build/run/test/test-unit/test-int
```

---

## 2. Feature Implementation List

### 2.1 Shared Infrastructure (Globally Reused)

| Module | Implementation File | Feature Points |
|---|---|---|
| Chain event indexer | `internal/indexer/indexer.go` | Range-polling sync (resumes from lastBlock+1); ABI parsing of ERC20/ERC721 Transfer events; idempotent persistence via the (tx_hash, log_index) unique constraint; **chain reorg detection** (compares the stored event block_hash against the current HeaderByNumber; affected events are marked ROLLBACK, the sync position is reset, deposit orders get reversal rollback, and BLOCK_ROLLBACK summary + per-order work orders are generated); broadcast-type events are reconciled against business documents on amount/address/receiver, and mismatches raise FUND_DIFF work orders |
| Transaction gateway | `internal/gateway/gateway.go` | Transaction assembly → signing → broadcast → state machine tracking (BROADCASTED→CONFIRMED→FINAL/FAILED/PENDING_TIMEOUT); business callbacks registered by bizType (multiple callbacks run in order with recover protection); pending timeout scan marks PENDING_TIMEOUT and triggers callbacks |
| Fund ledger | `internal/service/ledger.go` | Per-account ledger (row lock SELECT FOR UPDATE); **flows are insert-only** (each records pre/post balance and a unique flow number); reversal entries RED_ROLLBACK (the sign of the original flow is inverted; freeze-type restores frozen, balance-type restores total; reversing a reversal is forbidden); Credit/Debit/Freeze/Unfreeze/DebitFrozen; balance snapshot upsert; user liability aggregation (for reconciliation) |
| Risk control center | `internal/service/risk.go` | Address blacklist (idempotent add/query/interception); withdrawal limit checks (per-transaction limit → over-limit goes to manual risk review; daily cumulative limit) |
| Reconciliation center | `internal/service/check.go` | Three-dimension reconciliation: CEX_WALLET (on-chain hot wallet vs sum of user liabilities), STABLE_SPECIAL (on-chain dedicated account vs ledger dedicated account), RWA (on-chain totalSupply vs ledger shares); results EQUAL/SIDE_ACCOUNT/AMOUNT_NOT_MATCH; mismatches auto-generate FUND_DIFF work orders, **automatic account adjustment is forbidden** |
| Work order system | `internal/service/workorder.go` | Full life cycle of discrepancy/alert work orders: create → handle (PENDING→PROCESSING) → submit for review → review & close, with appendNote leaving an audit trail throughout |

### 2.2 CEX Deposit & Withdrawal Business Domain

| Feature | Implementation Notes |
|---|---|
| Deposit crediting | On-chain Transfer(to=hot wallet) event → blacklist interception (raises a work order) → external_user_id matched to the user account (failure raises a FUND_DIFF work order) → create a WAIT_CONFIRM order → once confirmations reach the threshold, crediting happens inside a transaction and the order is set to SUCCESS; if a rolled-back event is re-mined, the order can be re-activated (ROLLBACK→WAIT_CONFIRM) |
| Withdrawal application | Address validation → blacklist interception → limit check → within a transaction [create order → freeze balance] → large amounts go to RISK_AUDIT / small amounts go straight to ACCOUNT_AUDIT (flows carry biz_id; record-first-fix-later is forbidden) |
| Withdrawal approval flow | Risk first review (pass→ACCOUNT_AUDIT; reject→unfreeze+FAILED) → accountant re-check (pass→BROADCASTING+gateway broadcast; reject→unfreeze+FAILED) |
| Withdrawal final states | On-chain CONFIRMED→deduct frozen+SUCCESS; FAILED→auto-unfreeze+FAILED+work order; PENDING_TIMEOUT→stay frozen+work order, supporting **manual cancel** (unfreeze+FAILED) and **manual rebroadcast** |
| State machine guard | `model.CanWithdrawTransit` whitelist transition table; illegal state changes are always rejected |

### 2.3 RWA Certificate Business Domain

| Feature | Implementation Notes |
|---|---|
| Asset registration | Type validation (BOND/REAL_ESTATE/ACCOUNT_RECEIVABLE) → DRAFT registration order |
| Asset risk review | Pass→RISK_PASS; reject→stays DRAFT + work order |
| Certificate issuance | Asset must be RISK_PASS; re-issuance is forbidden when MINT_SUCCESS already exists; generate tokenID → gateway SubmitMintNFT; on-chain confirmation→ledger records RWA_NFT ownership (receiver matched to the user account; unclaimed goes to the RWA dedicated account + work order) and sets MINT_SUCCESS; failure→MINT_FAIL+work order, re-issue allowed |
| Redemption & payout | On-chain ownerOf verifies ownership→redemption amount = asset valuation→risk review→on approval, a stablecoin settlement order is created automatically (RWA_REDEEM, linked via stable_settle_id)→settlement succeeds on chain→redemption order TRANSFER_SUCCESS→gateway SubmitBurnNFT→burn confirmed→ledger deducts RWA_NFT to close out |

### 2.4 Stablecoin Settlement Business Domain

| Feature | Implementation Notes |
|---|---|
| Settlement order | Created in linkage with redemption (biz_type=RWA_REDEEM; other businesses may use OTHER); dual-sign review by accountant+risk control (approved→freeze the settlement dedicated account+AUDIT_PASS→gateway SubmitERC20Transfer; rejected→CHAIN_FAIL) |
| On-chain final states | CONFIRMED→DebitFrozen(SETTLE_PAY)+CHAIN_SUCCESS; FAILED→unfreeze+CHAIN_FAIL; timeout→work order for manual decision |

### 2.5 REST API (BasePath /api/v1, JWT Bearer, unified response body {code,msg,data})

**Permission matrix**: OPERATOR=business data entry; RISK=review/blacklists; ACCOUNTANT=fund re-check/reconciliation/work orders; ADMIN=full access; any logged-in role=read-only queries.

| Group | Endpoints (method path → role) |
|---|---|
| Authentication | POST /login (public) |
| Blacklist | POST /sys/blacklist/add (RISK); GET /sys/blacklist/list |
| CEX deposit/withdrawal | POST /withdraw/apply (OP); GET /withdraw/list, /withdraw/:id; POST /withdraw/:id/cancel, /withdraw/:id/rebroadcast (accountant); GET /recharge/list, /recharge/:id; POST /audit/withdraw/:id/risk (risk), /audit/withdraw/:id/fund (accountant) |
| RWA | POST /rwa/asset/create (OP); GET /rwa/asset/list; POST /rwa/asset/:id/audit (risk); POST /rwa/issue/create (OP); GET /rwa/issue/list; POST /rwa/redeem/apply (OP); GET /rwa/redeem/list; POST /rwa/redeem/:id/audit (risk) |
| Stablecoin | GET /stable/settle/list; POST /audit/stable/:id (accountant+risk dual sign) |
| Ledger/reconciliation/work orders | GET /account/balance/:account_id, /account/list, /flow/list; POST /check/manual (accountant); GET /check/list; GET /workorder/list; PUT /workorder/:id/handle, /workorder/:id/review (accountant) |
| System config | GET /config/chain/sync-point; PUT /config/chain/sync-point (ADMIN, manual position rollback) |
| Demo helpers | POST /demo/deposit, /demo/reorg, /demo/fail-next-tx (mock driver only, for end-to-end demonstration of chain anomaly scenarios) |

### 2.6 Scheduled Jobs (robfig/cron, second-level)

| Job | Schedule | Notes |
|---|---|---|
| Pending timeout scan | Every minute | BROADCASTED beyond threshold→PENDING_TIMEOUT+business callback+work order |
| Balance snapshot | Daily 00:10 | Upsert of balance snapshots for all accounts (reconciliation baseline) |
| Full reconciliation | Daily 01:30 | RunAll across three dimensions; mismatches auto-generate work orders |
| Chain sync | Persistent polling | Indexer Run (checkpoint resume) |

### 2.7 Database and Financial-Grade Constraints

- The 18 tables strictly align with the design document DDL: amounts NUMERIC(65,18); `available_balance` generated column; (tx_hash,log_index) unique idempotency; complete business indexes on flow tables
- **DB-level anti-tampering for fund flows**: a PL/pgSQL trigger in init.sql blocks UPDATE/DELETE on t_fund_flow (application-layer insert-only + DB fallback, double protection)
- Seed data: 4 roles and 4 users (admin/operator/accountant/risk, password 123456), demo user accounts (10000/5000 USDC), stablecoin dedicated account 100000, blacklist samples, sync positions; the mock chain syncs the hot wallet/dedicated account baseline balances to guarantee initial reconciliation

### 2.8 Dual Chain Drivers (Pluggable)

| Driver | Notes |
|---|---|
| mock (default) | In-memory simulated chain: automatic/manual block production, simulated deposits, **RequestReorg chain reorg**, FailNextTx transaction failure injection, SeedBalance baseline; runs the whole flow with zero dependencies |
| eth | go-ethereum ethclient real RPC (Sepolia): FilterLogs/Receipt polling/CallContract for balance & NFT queries/EIP-155 signed broadcast; switch by configuring operator_private_key |

---

## 3. Test Cases

### 3.1 Test Environment (No Local Database Installation Needed)

- `internal/testutil`: based on embedded-postgres (PG 16.9) — auto-downloads, starts the database, gives each case an isolated database (CREATE/DROP WITH FORCE), and assembles the service graph exactly like main.go; MockChain autoMine=0 for deterministic block production
- Supports `TEST_DATABASE_DSN` pointing to an external PG (shared-database mode auto-resets the schema)
- Windows adaptations: Locale("C")+Encoding("UTF8") (avoids initdb crashes on Chinese GBK locales); pinned to PG16 (PG18 Windows binaries are buggy)

### 3.2 Pure-Logic Unit Tests (No Database, All 4 Packages Pass)

| File | Case | Verified Point |
|---|---|---|
| `chain/types_test.go` | TestParseTransfer | ERC20 Transfer event topics/data correctly decode from/to/value |
| | TestParseTransferInvalid | returns false when topics are missing/empty |
| | TestTopicToAddress | address→topic→address round-trip consistency |
| | TestTopicToAddressStandardTopic | compatible with real-chain 66-character standard topics |
| `model/cex_test.go` | TestCanWithdrawTransit | all 12 legal transitions pass; all 7 illegal transitions (level skipping, terminal-state regression) are rejected |
| `pkg/u/util_test.go` | TestGenOrderNoUniqueness | order numbers generated with 2000 concurrent goroutines are globally unique with correct prefixes |
| | TestGenFlowNoUniqueness | flow numbers generated with 2000 concurrent goroutines are globally unique |
| | TestValidAddress | valid/invalid address judgment (length, prefix, non-hex) |
| | TestNormalizeAddress | case/space normalization |
| `service/pure_test.go` | TestCompareBalance | judgment of matched/one-sided entry/amount mismatch/precision-irrelevant |
| | TestToRawAmount | business amount→on-chain smallest unit (6-decimal precision, including decimal and precision edge cases) |

### 3.3 Integration Tests (internal/inttest, All Six Testing Key Points Pass)

Aligned one-by-one with Part 3 "Testing Key Points" of the API & Schema Design document:

**① TestPoint1_ChainRollbackRedReverse — chain rollback scenario**
After a 500 deposit is credited, a chain fork rollback is simulated (blocks 2~4 discarded); after one sync round, 7 checks are verified:
- Balance rolled back 10500→10000; order set to ROLLBACK
- A RED_ROLLBACK reversal flow is generated: amount -500, post_balance=10000, referencing the original tx_hash
- BLOCK_ROLLBACK work orders = 2 (per-order + summary); chain events set to ROLLBACK
- After the sync position is reset, the indexer catches up to the latest height again without re-consuming rolled-back events
- Reversing a reversal flow again is rejected (financial rule)

**② TestPoint2_EventIdempotent — event idempotency**
The same txHash+logIndex is re-pushed via two paths: scenario A resets the sync position so the indexer re-fetches (simulating RPC re-push); scenario B pushes directly via the business-layer OnDepositEvent. Verified: only 1 order / 1 chain event / 1 crediting flow each, and the balance is never double-booked.

**③ TestPoint3_ConcurrentWithdrawNoOverspend — withdrawal concurrency**
Balance 5000; 20 goroutines concurrently request 500 each. Verified: exactly 10 succeed / 10 are rejected (rejection reason: insufficient available balance); total=5000, frozen=5000 (freeze fully consumed and **no overdraft ever**, row locks serialize); failed transactions roll back leaving no orders; 10 FREEZE flows.

**④ TestPoint4_ReconciliationMismatchWorkOrder — reconciliation anomaly**
First verifies that the three-dimension baseline is all EQUAL with zero work orders; then the ledger is tampered with by -1000 to create a chain-vs-ledger discrepancy before reconciling. Verified: result AMOUNT_NOT_MATCH with chain=15000/ledger=14000 recorded; a FUND_DIFF work order is generated automatically; **the balance was not auto-adjusted by the system** and no new flows were added (automatic adjustment is forbidden).

**⑤ TestPoint5_FundFlowIntegrity — fund flow validation**
After the full pipeline (deposit 500 → withdraw 300 confirmed on chain), 5 checks are verified:
- 4 flows (SEED/deposit/freeze/withdrawal) with correct types and order; every operation must leave a flow
- pre/post chain continuity: pre[i]==post[i-1], first flow pre=0; balance-type post=pre+amount, freeze-type post=pre
- Flow numbers unique; last flow post == current ledger total (replay consistency)
- Withdrawal on-chain event amount/address validation passes with no false-positive discrepancy work orders
- Historical flow UPDATE is blocked by the DB trigger ("insert-only")

**⑥ TestPoint6_PendingTimeoutFrozenAndCancel — transaction pending timeout**
After a 500 withdrawal is broadcast, long-time non-mining is simulated and the timeout scan is triggered. Verified: both the broadcast record and the withdrawal order become PENDING_TIMEOUT; a WITHDRAW_FAIL alert work order is generated automatically; funds **stay frozen** (untouched before a manual decision); after manual cancel, funds are unfrozen (UNFREEZE flow), the order is FAILED, and the balance is intact.

### 3.4 Defects Found and Fixed by Testing (Evidence of Testing Value)

| # | Defect | Fix |
|---|---|---|
| 1 | Ledger flow post_balance mistakenly recorded the pre-change balance, breaking the audit chain | insertFlow explicitly computes the post total (balance-type and freeze-type handled separately) |
| 2 | Mock chain block hash was 73 characters, exceeding varchar(66), causing event persistence failure | genHash corrected to the standard 66 characters |
| 3 | GenFlowNo nanosecond timestamps collided under concurrency (duplication reproduced in testing) | switched to millisecond timestamps + 4 bytes of crypto/rand |
| 4 | Address topic zero-padding misalignment dropped the first character when decoding | padding computed to exactly 64 hex digits + last 40 digits parsed |

---

## 4. Running & Verification

```bash
# Full test suite (vet + pure-logic unit tests + six major integration tests)
make test
# Or run separately
go test ./internal/chain/ ./internal/model/ ./internal/pkg/u/ ./internal/service/ -count=1
go test ./internal/inttest/ -v -count=1 -timeout 9m

# Start the service (mock chain by default, :8080)
go run ./cmd/server
# Login to get a JWT: admin / 123456 (also operator / accountant / risk)
```

Switch to a real chain: in `config.yaml` set `chain.driver: eth` + `rpc_url` (Sepolia) + `operator_private_key`.
