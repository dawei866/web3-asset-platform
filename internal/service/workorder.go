package service

import (
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"web3-asset-platform/internal/model"
	"web3-asset-platform/internal/pkg/e"
	"web3-asset-platform/internal/pkg/notify"
	"web3-asset-platform/internal/pkg/u"
)

// WorkOrderService 统一工单系统
// 状态机：PENDING → PROCESSING → REVIEW → FINISHED（全程留痕审计）
type WorkOrderService struct {
	db       *gorm.DB
	notifier notify.Notifier
}

// NewWorkOrderService 构造（notifier: 工单告警外发，nil=仅日志）
func NewWorkOrderService(db *gorm.DB, notifier notify.Notifier) *WorkOrderService {
	if notifier == nil {
		notifier = notify.LoggerNotifier{}
	}
	return &WorkOrderService{db: db, notifier: notifier}
}

// CreateParam 工单创建参数
type CreateParam struct {
	WorkType    string // FUND_DIFF/WITHDRAW_FAIL/BLOCK_ROLLBACK/RWA_REDEEM_FAIL/RISK_ALERT
	BizType     string
	BizID       int64
	Description string
}

// Create 新建工单（系统自动触发或人工创建）
func (s *WorkOrderService) Create(operatorID int64, p CreateParam) (*model.WorkOrder, error) {
	wo := model.WorkOrder{
		OrderNo:        u.GenOrderNo(u.PrefixWorkOrder),
		WorkType:       p.WorkType,
		BizType:        p.BizType,
		BizID:          p.BizID,
		Description:    p.Description,
		Status:         model.WorkOrderPending,
		CreateOperator: operatorID,
	}
	if err := s.db.Create(&wo).Error; err != nil {
		return nil, err
	}
	// 差异/告警类工单创建即外发通知（可观测性：对账不平、回滚、超时、风控预警）
	s.notifier.Notify("工单["+wo.WorkType+"]", wo.Description)
	return &wo, nil
}

// List 工单分页查询
func (s *WorkOrderService) List(status, workType string, pageNum, pageSize int) (int64, []model.WorkOrder, error) {
	q := s.db.Model(&model.WorkOrder{})
	if status != "" {
		q = q.Where("status = ?", status)
	}
	if workType != "" {
		q = q.Where("work_type = ?", workType)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return 0, nil, err
	}
	var list []model.WorkOrder
	err := q.Order("id DESC").Offset((pageNum - 1) * pageSize).Limit(pageSize).Find(&list).Error
	return total, list, err
}

// Get 工单详情
func (s *WorkOrderService) Get(id int64) (*model.WorkOrder, error) {
	var wo model.WorkOrder
	err := s.db.First(&wo, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, e.New(e.CodeNotFound, "工单不存在")
	}
	return &wo, err
}

// Handle 工单处理：PENDING→PROCESSING（受理处理）
func (s *WorkOrderService) Handle(id, operatorID int64, note string) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		var wo model.WorkOrder
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&wo, "id = ?", id).Error; err != nil {
			return err
		}
		if wo.Status != model.WorkOrderPending && wo.Status != model.WorkOrderProcessing {
			return e.New(e.CodeStatusInvalid, "工单状态不允许处理: "+wo.Status)
		}
		return tx.Model(&wo).Updates(map[string]interface{}{
			"status":          model.WorkOrderProcessing,
			"handle_operator": operatorID,
			"handle_note":     appendNote(wo.HandleNote, "处理", operatorID, note),
			"update_time":     gorm.Expr("now()"),
		}).Error
	})
}

// SubmitReview 提交复核：PROCESSING→REVIEW
func (s *WorkOrderService) SubmitReview(id, operatorID int64, note string) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		var wo model.WorkOrder
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&wo, "id = ?", id).Error; err != nil {
			return err
		}
		if wo.Status != model.WorkOrderProcessing {
			return e.New(e.CodeStatusInvalid, "工单状态不允许提交复核: "+wo.Status)
		}
		return tx.Model(&wo).Updates(map[string]interface{}{
			"status":          model.WorkOrderReview,
			"handle_operator": operatorID,
			"handle_note":     appendNote(wo.HandleNote, "提交复核", operatorID, note),
			"update_time":     gorm.Expr("now()"),
		}).Error
	})
}

// ReviewFinish 复核完结：REVIEW→FINISHED
func (s *WorkOrderService) ReviewFinish(id, operatorID int64, note string) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		var wo model.WorkOrder
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&wo, "id = ?", id).Error; err != nil {
			return err
		}
		if wo.Status != model.WorkOrderReview {
			return e.New(e.CodeStatusInvalid, "工单状态不允许复核完结: "+wo.Status)
		}
		return tx.Model(&wo).Updates(map[string]interface{}{
			"status":          model.WorkOrderFinished,
			"review_operator": operatorID,
			"handle_note":     appendNote(wo.HandleNote, "复核完结", operatorID, note),
			"update_time":     gorm.Expr("now()"),
		}).Error
	})
}

// appendNote 工单留痕：操作人/操作类型/备注 追加到处理记录
func appendNote(old, action string, operatorID int64, note string) string {
	stamp := time.Now().Format("2006-01-02 15:04:05")
	line := "[" + stamp + "][" + action + " 操作人#" + fmt.Sprintf("%d", operatorID) + "] " + note
	if old == "" {
		return line
	}
	return old + "\n" + line
}
