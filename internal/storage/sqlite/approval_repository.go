package sqlite

import (
	"context"
	"errors"
	"gorm.io/gorm"
	"time"
)

var errApprovalNotActive = errors.New("matching approval is not active")

type ApprovalRecord struct {
	ID            string `gorm:"primaryKey"`
	RunID         string `gorm:"index"`
	PlanVersion   int
	SnapshotHash  string
	Decision      string
	Actor         string
	CreatedAt     time.Time
	InvalidatedAt *time.Time
	ConsumedAt    *time.Time
}
type ApprovalRepository struct{ db *gorm.DB }

func NewApprovalRepository(db *gorm.DB) *ApprovalRepository { return &ApprovalRepository{db: db} }
func (r *ApprovalRepository) Save(ctx context.Context, record ApprovalRecord) error {
	return r.db.WithContext(ctx).Create(&record).Error
}
func (r *ApprovalRepository) Current(ctx context.Context, runID string, planVersion int) (ApprovalRecord, error) {
	var out ApprovalRecord
	err := r.db.WithContext(ctx).Where("run_id = ? AND plan_version = ? AND decision = ? AND invalidated_at IS NULL", runID, planVersion, "approved").Order("created_at DESC").First(&out).Error
	return out, err
}
func (r *ApprovalRepository) Invalidate(ctx context.Context, runID string) error {
	now := time.Now().UTC()
	return r.db.WithContext(ctx).Model(&ApprovalRecord{}).Where("run_id = ? AND invalidated_at IS NULL", runID).Update("invalidated_at", now).Error
}

// Consume atomically marks the matching active approval as used. It returns false
// when the approval does not exist, does not match the immutable plan, or was
// already consumed.
func (r *ApprovalRepository) Consume(ctx context.Context, runID string, planVersion int, snapshotHash string) (bool, error) {
	now := time.Now().UTC()
	result := r.db.WithContext(ctx).Model(&ApprovalRecord{}).
		Where("run_id = ? AND plan_version = ? AND snapshot_hash = ? AND decision = ? AND invalidated_at IS NULL AND consumed_at IS NULL", runID, planVersion, snapshotHash, "approved").
		Update("consumed_at", now)
	return result.RowsAffected == 1, result.Error
}

// ConsumeAndMarkExecuting atomically consumes an approved snapshot and moves
// the matching persisted task into EXECUTING. A false result leaves both rows
// unchanged, so another process cannot lose an approval on a stale task state.
func (r *ApprovalRepository) ConsumeAndMarkExecuting(ctx context.Context, runID string, planVersion int, snapshotHash string, expectedVersion uint64) (bool, error) {
	now := time.Now().UTC()
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		consumed := tx.Model(&ApprovalRecord{}).
			Where("run_id = ? AND plan_version = ? AND snapshot_hash = ? AND decision = ? AND invalidated_at IS NULL AND consumed_at IS NULL", runID, planVersion, snapshotHash, "approved").
			Update("consumed_at", now)
		if consumed.Error != nil {
			return consumed.Error
		}
		if consumed.RowsAffected != 1 {
			return errApprovalNotActive
		}
		// Check state as well as the version: only the immutable approved plan
		// can consume this credential. The outer transaction rolls back consume.
		var current TaskRecord
		if err := tx.First(&current, "id = ?", runID).Error; err != nil {
			return err
		}
		if current.RowVersion != expectedVersion {
			return ErrTaskVersionConflict
		}
		if current.State != "AWAITING_APPROVAL" || current.PlanVersion != planVersion || current.ApprovalHash != snapshotHash || !current.ApprovalGranted {
			return errApprovalNotActive
		}
		if err := UpdateTaskCAS(tx, runID, expectedVersion, map[string]any{"state": "EXECUTING", "updated_at": now}); err != nil {
			return err
		}
		_, err := NewEventRepository(tx).Append(ctx, runID, "state.changed", map[string]string{"state": "EXECUTING"})
		return err
	})
	if errors.Is(err, errApprovalNotActive) {
		return false, nil
	}
	return err == nil, err
}

// GrantTaskApproval stores the exact Runner credential and its Council approval
// in the same transaction. A crash cannot leave an active approval paired with
// credentials from a previous approval of the same plan.
func (r *ApprovalRepository) GrantTaskApproval(ctx context.Context, record ApprovalRecord, signature string, expiresAt int64, nonce string, expectedVersion uint64) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		now := time.Now().UTC()
		if err := tx.Model(&ApprovalRecord{}).Where("run_id = ? AND invalidated_at IS NULL", record.RunID).Update("invalidated_at", now).Error; err != nil {
			return err
		}
		if err := tx.Create(&record).Error; err != nil {
			return err
		}
		var current TaskRecord
		if err := tx.First(&current, "id = ?", record.RunID).Error; err != nil {
			return err
		}
		if current.RowVersion != expectedVersion {
			return ErrTaskVersionConflict
		}
		if current.State != "AWAITING_APPROVAL" || current.PlanVersion != record.PlanVersion || current.ApprovalHash != record.SnapshotHash {
			return errApprovalNotActive
		}
		if err := UpdateTaskCAS(tx, record.RunID, expectedVersion, map[string]any{
			"approval_granted": true, "approval_signature": signature, "approval_expires_at": expiresAt, "approval_nonce": nonce, "updated_at": now,
		}); err != nil {
			return err
		}
		_, err := NewEventRepository(tx).Append(ctx, record.RunID, "approval.created", map[string]any{"plan_version": record.PlanVersion, "approval_hash": record.SnapshotHash})
		return err
	})
}
