package sqlite

import (
	"context"
	"errors"
	"math"

	"gorm.io/gorm"
)

var ErrTaskVersionConflict = errors.New("task row version conflict; reload the task before retrying")

// UpdateTaskCAS must also be used inside approval/rejection transactions so
// their dependent records roll back when the caller's task snapshot is stale.
func UpdateTaskCAS(db *gorm.DB, id string, expected uint64, changes map[string]any) error {
	// SQLite integers are signed. Refuse exhaustion instead of losing monotonicity.
	if expected >= math.MaxInt64 {
		return ErrTaskVersionConflict
	}
	changes["row_version"] = expected + 1
	result := db.Model(&TaskRecord{}).Where("id = ? AND row_version = ?", id, expected).Updates(changes)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrTaskVersionConflict
	}
	return nil
}

// CreateTask inserts only; an ID collision must never turn into an update.
func (r *TaskRepository) CreateTask(ctx context.Context, record *TaskRecord) error {
	record.RowVersion = 1
	return r.db.WithContext(ctx).Create(record).Error
}
