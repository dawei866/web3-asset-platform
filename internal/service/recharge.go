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

// RechargeService CEX充值业务（被动充值：监听链上 ERC20 Transfer → 热钱包）
type RechargeService struct {
	db        *gorm.DB
	ledger    *LedgerService
	risk      *RiskService
	workorder *WorkOrderService
	sys       *sysconf.Store // 动态确认阈值（后台可配置热更新）
	chainID   int64
	confirmThreshold int
	decimals  int32
	usdcContract string
}

// NewRechargeService 构造
func NewRechargeService(db *gorm.DB, ledger *LedgerService, risk *RiskService, wo *WorkOrderService,
	sys *sysconf.Store, chainID int64, confirmThreshold int, decimals int32, usdcContract string) *RechargeService {
	return &RechargeService{
		db: db, ledger: ledger, risk: risk, workorder: wo, sys: sys,
		chainID: chainID, confirmThreshold: confirmThreshold,
		decimals: decimals, usdcContract: usdcContract,
	}
}

// OnDepositEvent 处理充值链事件（索引器调用）。
// 幂等：tx_hash+log_index 唯一约束；重复推送直接跳过。
// 返回 (eventType string, err)
func (s *RechargeService) OnDepositEvent(txHash string, logIndex uint64, blockNumber int64, blockHash, fromAddress, toAddress string, rawAmount decimal.Decimal) error {
	// 幂等检查：订单已存在则跳过（包括回滚后重复推送）
	existed, err := s.orderExists(txHash, logIndex)
	if err != nil {
		return err
	}
	if existed {
		return nil
	}

	// 风控：地址风险标签检查（BLACK拦截不记账；FREEZE/WATCH预警但正常入账）
	tag, hit := s.risk.CheckAddress(s.chainID, fromAddress)
	if hit {
		if tag == model.RiskTagBlack {
			_, _ = s.workorder.Create(0, CreateParam{
				WorkType: model.WorkTypeFundDiff,
				BizType:  "RECHARGE_ORDER",
				Description: fmt.Sprintf("充值拦截: 黑名单地址 %s 转入 %s USDC, tx=%s", fromAddress, rawAmount.String(), txHash),
			})
			return nil
		}
		// FREEZE/WATCH：预警留痕，业务继续
		_, _ = s.workorder.Create(0, CreateParam{
			WorkType:    model.WorkTypeRiskAlert,
			BizType:     "RECHARGE_ORDER",
			Description: fmt.Sprintf("充值风险预警: 地址 %s 命中[%s]标签 tx=%s amount=%s", fromAddress, tag, txHash, rawAmount.String()),
		})
	}

	// 解析目标账户：external_user_id 即用户充值地址（演示约定，见README）
	var account model.Account
	err = s.db.Where("account_type = ? AND external_user_id = ?", model.AccountTypeUser, u.NormalizeAddress(fromAddress)).First(&account).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		// 无法定位归属用户：不入账，落差异工单人工核查
		_, _ = s.workorder.Create(0, CreateParam{
			WorkType: model.WorkTypeFundDiff,
			BizType:  "RECHARGE_ORDER",
			Description: fmt.Sprintf("充值来源地址无法匹配用户账户: from=%s tx=%s amount=%s", fromAddress, txHash, rawAmount.String()),
		})
		return nil
	}
	if err != nil {
		return err
	}

	// 创建充值订单（待确认）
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

// orderExists 幂等判断
func (s *RechargeService) orderExists(txHash string, logIndex uint64) (bool, error) {
	var cnt int64
	err := s.db.Model(&model.RechargeOrder{}).
		Where("tx_hash = ? AND log_index = ?", txHash, logIndex).Count(&cnt).Error
	return cnt > 0, err
}

// ReactivateOrder 回滚后交易重新打包：订单从 ROLLBACK 恢复为 WAIT_CONFIRM
// （金融语义：原冲红已回退余额，重新确认后将再次记账）
func (s *RechargeService) ReactivateOrder(txHash string, logIndex int64, blockNumber int64) error {
	return s.db.Model(&model.RechargeOrder{}).
		Where("tx_hash = ? AND log_index = ? AND order_status = ?", txHash, logIndex, model.RechargeRollback).
		Updates(map[string]interface{}{
			"order_status":    model.RechargeWaitConfirm,
			"current_confirm": 1,
			"update_time":     gorm.Expr("now()"),
		}).Error
}

// UpdateConfirmations 刷新待确认订单的区块确认数；达到阈值则记账入账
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
			// 未达阈值：仅更新确认数
			s.db.Model(&model.RechargeOrder{}).Where("id = ?", o.ID).
				Update("current_confirm", confirms)
			continue
		}
		// 达到确认阈值：事务记账 + 订单置成功
		cerr := s.db.Transaction(func(tx *gorm.DB) error {
			// 行锁订单防止与回滚流程并发
			var lockOrder model.RechargeOrder
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&lockOrder, "id = ?", o.ID).Error; err != nil {
				return err
			}
			if lockOrder.OrderStatus != model.RechargeWaitConfirm {
				return nil // 已被并发处理（如回滚）
			}
			if err := s.ledger.Credit(tx, FlowParam{
				AccountID:   o.TargetAccountID,
				AssetSymbol: o.AssetSymbol,
				Amount:      o.Amount,
				FlowType:    model.FlowTypeRecharge,
				BizType:     "RECHARGE_ORDER",
				BizID:       o.ID,
				TxHash:      o.TxHash,
				Remark:      "充值入账 " + o.OrderNo,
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

// RollbackFrom 区块回滚冲红：从 fromBlock 起已入账的充值订单全部回退
//   - SUCCESS 订单：生成 RED_ROLLBACK 冲红流水，扣回余额，订单置 ROLLBACK
//   - WAIT_CONFIRM 订单：尚未入账，直接置 ROLLBACK
func (s *RechargeService) RollbackFrom(fromBlock int64) error {
	// 找出区块区间内所有充值订单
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
			// 查原入账流水并冲红
			var flow model.FundFlow
			if err := s.db.Where("biz_type = ? AND biz_id = ?", "RECHARGE_ORDER", o.ID).
				Order("id DESC").First(&flow).Error; err != nil {
				continue
			}
			err := s.db.Transaction(func(tx *gorm.DB) error {
				if err := s.ledger.Reverse(tx, &flow, "RECHARGE_ORDER", o.ID, "区块回滚"); err != nil {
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
				Description: fmt.Sprintf("区块回滚: 充值单 %s (tx=%s, 金额%s) 已自动冲红回退", o.OrderNo, o.TxHash, o.Amount.String()),
			})
		case model.RechargeWaitConfirm:
			// 未入账，无需冲红
			s.db.Model(&model.RechargeOrder{}).Where("id = ?", o.ID).
				Updates(map[string]interface{}{
					"order_status": model.RechargeRollback,
					"update_time":  gorm.Expr("now()"),
				})
		}
	}
	return nil
}

// eventBlockNumber 通过事件表查询订单所在区块高度
func (s *RechargeService) eventBlockNumber(txHash string) (int64, error) {
	var ev model.ChainEventRaw
	err := s.db.Select("block_number").Where("tx_hash = ?", txHash).First(&ev).Error
	return ev.BlockNumber, err
}

// List 充值订单分页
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

// Get 充值订单详情
func (s *RechargeService) Get(id int64) (*model.RechargeOrder, error) {
	var o model.RechargeOrder
	err := s.db.First(&o, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, e.New(e.CodeNotFound, "充值订单不存在")
	}
	return &o, err
}
