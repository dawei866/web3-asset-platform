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

// WorkOrderService is the unified work order system.
// State machine: PENDING → PROCESSING → REVIEW → FINISHED (full audit trail)
type WorkOrderService struct {
	db       *gorm.DB
	notifier notify.Notifier
}

// NewWorkOrderService constructs the service (notifier: work order alert delivery, nil=log only).
func NewWorkOrderService(db *gorm.DB, notifier notify.Notifier) *WorkOrderService {
	if notifier == nil {
		notifier = notify.LoggerNotifier{}
	}
	return &WorkOrderService{db: db, notifier: notifier}
}

// CreateParam carries work order creation parameters
type CreateParam struct {
	WorkType    string // FUND_DIFF/WITHDRAW_FAIL/BLOCK_ROLLBACK/RWA_REDEEM_FAIL/RISK_ALERT
	BizType     string
	BizID       int64
	Description string
}

// Create creates a new work order (system-triggered or manually created).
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
	// difference/alert work orders notify immediately on creation (observability: reconciliation imbalance, rollback, timeout, risk alerts)
	s.notifier.Notify("Work order ["+wo.WorkType+"]", wo.Description)
	return &wo, nil
}

// List queries work orders with pagination.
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

// Get returns work order details.
func (s *WorkOrderService) Get(id int64) (*model.WorkOrder, error) {
	var wo model.WorkOrder
	err := s.db.First(&wo, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, e.New(e.CodeNotFound, "Work order not found")
	}
	return &wo, err
}

// Handle processes a work order: PENDING→PROCESSING (accept and process)
func (s *WorkOrderService) Handle(id, operatorID int64, note string) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		var wo model.WorkOrder
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&wo, "id = ?", id).Error; err != nil {
			return err
		}
		if wo.Status != model.WorkOrderPending && wo.Status != model.WorkOrderProcessing {
			return e.New(e.CodeStatusInvalid, "Work order status does not allow processing: "+wo.Status)
		}
		return tx.Model(&wo).Updates(map[string]interface{}{
			"status":          model.WorkOrderProcessing,
			"handle_operator": operatorID,
			"handle_note":     appendNote(wo.HandleNote, "handled", operatorID, note),
			"update_time":     gorm.Expr("now()"),
		}).Error
	})
}

// SubmitReview submits for review: PROCESSING→REVIEW
func (s *WorkOrderService) SubmitReview(id, operatorID int64, note string) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		var wo model.WorkOrder
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&wo, "id = ?", id).Error; err != nil {
			return err
		}
		if wo.Status != model.WorkOrderProcessing {
			return e.New(e.CodeStatusInvalid, "Work order status does not allow submitting for review: "+wo.Status)
		}
		return tx.Model(&wo).Updates(map[string]interface{}{
			"status":          model.WorkOrderReview,
			"handle_operator": operatorID,
			"handle_note":     appendNote(wo.HandleNote, "submitted for review", operatorID, note),
			"update_time":     gorm.Expr("now()"),
		}).Error
	})
}

// ReviewFinish finishes after review: REVIEW→FINISHED
func (s *WorkOrderService) ReviewFinish(id, operatorID int64, note string) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		var wo model.WorkOrder
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&wo, "id = ?", id).Error; err != nil {
			return err
		}
		if wo.Status != model.WorkOrderReview {
			return e.New(e.CodeStatusInvalid, "Work order status does not allow review completion: "+wo.Status)
		}
		return tx.Model(&wo).Updates(map[string]interface{}{
			"status":          model.WorkOrderFinished,
			"review_operator": operatorID,
			"handle_note":     appendNote(wo.HandleNote, "review finished", operatorID, note),
			"update_time":     gorm.Expr("now()"),
		}).Error
	})
}

// appendNote keeps the work order audit trail: appends operator/action type/remark to the handling record
func appendNote(old, action string, operatorID int64, note string) string {
	stamp := time.Now().Format("2006-01-02 15:04:05")
	line := "[" + stamp + "][" + action + " operator #" + fmt.Sprintf("%d", operatorID) + "] " + note
	if old == "" {
		return line
	}
	return old + "\n" + line
}
