package service

import (
	"errors"
	"fmt"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"web3-asset-platform/internal/model"
	"web3-asset-platform/internal/pkg/e"
	"web3-asset-platform/internal/pkg/sysconf"
	"web3-asset-platform/internal/pkg/u"
)

// RechargeService handles CEX deposit business (passive deposits: listening to on-chain ERC20 Transfer → hot wallet)
type RechargeService struct {
	db               *gorm.DB
	ledger           *LedgerService
	risk             *RiskService
	workorder        *WorkOrderService
	sys              *sysconf.Store // dynamic confirmation threshold (hot-reloadable via the admin console)
	chainID          int64
	confirmThreshold int
	decimals         int32
	usdcContract     string
}

// NewRechargeService constructs the service.
func NewRechargeService(db *gorm.DB, ledger *LedgerService, risk *RiskService, wo *WorkOrderService,
	sys *sysconf.Store, chainID int64, confirmThreshold int, decimals int32, usdcContract string) *RechargeService {
	return &RechargeService{
		db: db, ledger: ledger, risk: risk, workorder: wo, sys: sys,
		chainID: chainID, confirmThreshold: confirmThreshold,
		decimals: decimals, usdcContract: usdcContract,
	}
}

// OnDepositEvent handles a deposit chain event (called by the indexer).
// Idempotent: tx_hash+log_index unique constraint; duplicate pushes are skipped directly.
// Returns (eventType string, err)
func (s *RechargeService) OnDepositEvent(txHash string, logIndex uint64, blockNumber int64, blockHash, fromAddress, toAddress string, rawAmount decimal.Decimal) error {
	// idempotency check: skip if the order already exists (including duplicate pushes after rollback)
	existed, err := s.orderExists(txHash, logIndex)
	if err != nil {
		return err
	}
	if existed {
		return nil
	}

	// risk control: address risk-tag check (BLACK blocks without crediting; FREEZE/WATCH alerts but credits normally)
	tag, hit := s.risk.CheckAddress(s.chainID, fromAddress)
	if hit {
		if tag == model.RiskTagBlack {
			_, _ = s.workorder.Create(0, CreateParam{
				WorkType:    model.WorkTypeFundDiff,
				BizType:     "RECHARGE_ORDER",
				Description: fmt.Sprintf("Deposit blocked: blacklisted address %s sent %s USDC, tx=%s", fromAddress, rawAmount.String(), txHash),
			})
			return nil
		}
		// FREEZE/WATCH: record the alert, business continues
		_, _ = s.workorder.Create(0, CreateParam{
			WorkType:    model.WorkTypeRiskAlert,
			BizType:     "RECHARGE_ORDER",
			Description: fmt.Sprintf("Deposit risk alert: address %s hit tag [%s] tx=%s amount=%s", fromAddress, tag, txHash, rawAmount.String()),
		})
	}

	// resolve the target account: external_user_id is the user's deposit address (demo convention, see README)
	var account model.Account
	err = s.db.Where("account_type = ? AND external_user_id = ?", model.AccountTypeUser, u.NormalizeAddress(fromAddress)).First(&account).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		// cannot locate the owning user: do not credit, raise a difference work order for manual review
		_, _ = s.workorder.Create(0, CreateParam{
			WorkType:    model.WorkTypeFundDiff,
			BizType:     "RECHARGE_ORDER",
			Description: fmt.Sprintf("Deposit source address does not match any user account: from=%s tx=%s amount=%s", fromAddress, txHash, rawAmount.String()),
		})
		return nil
	}
	if err != nil {
		return err
	}

	// create the deposit order (awaiting confirmation)
	order := model.RechargeOrder{
		OrderNo:          u.GenOrderNo(u.PrefixRecharge),
		ChainID:          s.chainID,
		TxHash:           txHash,
		LogIndex:         int64(logIndex),
		FromAddress:      u.NormalizeAddress(fromAddress),
		ContractAddress:  s.usdcContract,
		AssetSymbol:      model.AssetUSDC,
		Amount:           rawAmount,
		TargetAccountID:  account.ID,
		ConfirmThreshold: int(s.sys.Int64(sysconf.KeyConfirmThreshold, int64(s.confirmThreshold))),
		CurrentConfirm:   1,
		OrderStatus:      model.RechargeWaitConfirm,
	}
	return s.db.Create(&order).Error
}

// orderExists performs the idempotency check.
func (s *RechargeService) orderExists(txHash string, logIndex uint64) (bool, error) {
	var cnt int64
	err := s.db.Model(&model.RechargeOrder{}).
		Where("tx_hash = ? AND log_index = ?", txHash, logIndex).Count(&cnt).Error
	return cnt > 0, err
}

// ReactivateOrder restores an order from ROLLBACK to WAIT_CONFIRM when its transaction is repackaged after rollback.
// (Financial semantics: the original reversal already restored the balance; crediting will happen again after reconfirmation)
func (s *RechargeService) ReactivateOrder(txHash string, logIndex int64, blockNumber int64) error {
	return s.db.Model(&model.RechargeOrder{}).
		Where("tx_hash = ? AND log_index = ? AND order_status = ?", txHash, logIndex, model.RechargeRollback).
		Updates(map[string]interface{}{
			"order_status":    model.RechargeWaitConfirm,
			"current_confirm": 1,
			"update_time":     gorm.Expr("now()"),
		}).Error
}

// UpdateConfirmations refreshes the block confirmations of pending orders; credits them once the threshold is reached.
func (s *RechargeService) UpdateConfirmations(latestHeight int64) (confirmed int, err error) {
	var pendings []model.RechargeOrder
	err = s.db.Where("order_status = ?", model.RechargeWaitConfirm).Find(&pendings).Error
	if err != nil {
		return 0, err
	}
	confirmed = 0
	for _, o := range pendings {
		blockNumber, berr := s.eventBlockNumber(o.TxHash)
		if berr != nil {
			continue
		}
		confirms := int(latestHeight - blockNumber + 1)
		if confirms < 1 {
			confirms = 1
		}
		if confirms < o.ConfirmThreshold {
			// below threshold: update the confirmation count only
			s.db.Model(&model.RechargeOrder{}).Where("id = ?", o.ID).
				Update("current_confirm", confirms)
			continue
		}
		// threshold reached: book in a transaction + mark the order successful
		cerr := s.db.Transaction(func(tx *gorm.DB) error {
			// row-lock the order to prevent races with the rollback flow
			var lockOrder model.RechargeOrder
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&lockOrder, "id = ?", o.ID).Error; err != nil {
				return err
			}
			if lockOrder.OrderStatus != model.RechargeWaitConfirm {
				return nil // already handled concurrently (e.g. rollback)
			}
			if err := s.ledger.Credit(tx, FlowParam{
				AccountID:   o.TargetAccountID,
				AssetSymbol: o.AssetSymbol,
				Amount:      o.Amount,
				FlowType:    model.FlowTypeRecharge,
				BizType:     "RECHARGE_ORDER",
				BizID:       o.ID,
				TxHash:      o.TxHash,
				Remark:      "deposit crediting " + o.OrderNo,
			}); err != nil {
				return err
			}
			return tx.Model(&model.RechargeOrder{}).Where("id = ?", o.ID).
				Updates(map[string]interface{}{
					"order_status":    model.RechargeSuccess,
					"current_confirm": confirms,
					"update_time":     gorm.Expr("now()"),
				}).Error
		})
		if cerr != nil {
			return confirmed, cerr
		}
		confirmed++
	}
	return confirmed, nil
}

// RollbackFrom reverses credited deposit orders from fromBlock onward on block rollback:
//   - SUCCESS orders: generate a RED_ROLLBACK reversal flow, restore the balance, set the order to ROLLBACK
//   - WAIT_CONFIRM orders: not yet credited, set to ROLLBACK directly
func (s *RechargeService) RollbackFrom(fromBlock int64) error {
	// find all deposit orders within the block range
	var orders []model.RechargeOrder
	err := s.db.Joins("JOIN t_chain_event_raw ev ON ev.tx_hash = t_recharge_order.tx_hash AND ev.log_index = t_recharge_order.log_index").
		Where("ev.block_number >= ? AND t_recharge_order.order_status IN ?", fromBlock,
			[]string{model.RechargeSuccess, model.RechargeWaitConfirm}).
		Find(&orders).Error
	if err != nil {
		return err
	}
	for _, o := range orders {
		switch o.OrderStatus {
		case model.RechargeSuccess:
			// find the original crediting flow and reverse it
			var flow model.FundFlow
			if err := s.db.Where("biz_type = ? AND biz_id = ?", "RECHARGE_ORDER", o.ID).
				Order("id DESC").First(&flow).Error; err != nil {
				continue
			}
			err := s.db.Transaction(func(tx *gorm.DB) error {
				if err := s.ledger.Reverse(tx, &flow, "RECHARGE_ORDER", o.ID, "block rollback"); err != nil {
					return err
				}
				return tx.Model(&model.RechargeOrder{}).Where("id = ?", o.ID).
					Updates(map[string]interface{}{
						"order_status": model.RechargeRollback,
						"update_time":  gorm.Expr("now()"),
					}).Error
			})
			if err != nil {
				return err
			}
			_, _ = s.workorder.Create(0, CreateParam{
				WorkType:    model.WorkTypeBlockRollback,
				BizType:     "RECHARGE_ORDER",
				BizID:       o.ID,
				Description: fmt.Sprintf("Block rollback: deposit order %s (tx=%s, amount %s) automatically reversed and restored", o.OrderNo, o.TxHash, o.Amount.String()),
			})
		case model.RechargeWaitConfirm:
			// not credited, no reversal needed
			s.db.Model(&model.RechargeOrder{}).Where("id = ?", o.ID).
				Updates(map[string]interface{}{
					"order_status": model.RechargeRollback,
					"update_time":  gorm.Expr("now()"),
				})
		}
	}
	return nil
}

// eventBlockNumber queries the block height of the order's event via the event table.
func (s *RechargeService) eventBlockNumber(txHash string) (int64, error) {
	var ev model.ChainEventRaw
	err := s.db.Select("block_number").Where("tx_hash = ?", txHash).First(&ev).Error
	return ev.BlockNumber, err
}

// List lists deposit orders with pagination.
func (s *RechargeService) List(status string, pageNum, pageSize int) (int64, []model.RechargeOrder, error) {
	q := s.db.Model(&model.RechargeOrder{})
	if status != "" {
		q = q.Where("order_status = ?", status)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return 0, nil, err
	}
	var list []model.RechargeOrder
	err := q.Order("id DESC").Offset((pageNum - 1) * pageSize).Limit(pageSize).Find(&list).Error
	return total, list, err
}

// Get returns deposit order details.
func (s *RechargeService) Get(id int64) (*model.RechargeOrder, error) {
	var o model.RechargeOrder
	err := s.db.First(&o, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, e.New(e.CodeNotFound, "Deposit order not found")
	}
	return &o, err
}
