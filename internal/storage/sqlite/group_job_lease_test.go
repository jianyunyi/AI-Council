package sqlite

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func openRequirementRepoForLeaseTest(t *testing.T) *RequirementRepo {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "requirements.db"))
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	return NewRequirementRepo(db)
}

func queuedLeaseJob(id, serial string, now time.Time) *GroupJobRecord {
	return &GroupJobRecord{
		ID: id, GroupID: "group-1", RequirementID: "req-" + id, Kind: "propose",
		State: "queued", SerialKey: serial, MaxAttempts: 3, AvailableAt: now,
		CreatedAt: now, UpdatedAt: now,
	}
}

func TestGroupJobLeaseEpochFencesExpiredOwner(t *testing.T) {
	ctx := context.Background()
	repo := openRequirementRepoForLeaseTest(t)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	job := queuedLeaseJob("job-1", "group-1:assignee-1", now)
	require.NoError(t, repo.EnqueueJob(ctx, job))

	claimed, err := repo.ClaimJob(ctx, job.ID, "worker-a", now, now.Add(time.Minute))
	require.NoError(t, err)
	require.True(t, claimed)
	first, err := repo.GetJob(ctx, job.ID)
	require.NoError(t, err)
	require.EqualValues(t, 1, first.LeaseEpoch)
	require.NoError(t, repo.AssertJobLease(ctx, job.ID, "worker-a", first.LeaseEpoch, now.Add(10*time.Second)))

	renewedAt := now.Add(30 * time.Second)
	renewedUntil := now.Add(2 * time.Minute)
	require.NoError(t, repo.RenewJobLease(ctx, job.ID, "worker-a", first.LeaseEpoch, renewedAt, renewedUntil))
	rows, err := repo.RequeueExpiredLeases(ctx, now.Add(90*time.Second))
	require.NoError(t, err)
	require.Empty(t, rows, "a renewed lease must not be requeued at its former expiry")
	require.ErrorIs(t, repo.CompleteJob(ctx, job.ID, "worker-a", 0, now.Add(90*time.Second)), ErrJobLeaseLost)

	rows, err = repo.RequeueExpiredLeases(ctx, now.Add(3*time.Minute))
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "queued", rows[0].State)

	claimed, err = repo.ClaimJob(ctx, job.ID, "worker-b", now.Add(3*time.Minute), now.Add(4*time.Minute))
	require.NoError(t, err)
	require.True(t, claimed)
	second, err := repo.GetJob(ctx, job.ID)
	require.NoError(t, err)
	require.EqualValues(t, 2, second.LeaseEpoch)
	require.ErrorIs(t, repo.CompleteJob(ctx, job.ID, "worker-a", first.LeaseEpoch, now.Add(3*time.Minute+time.Second)), ErrJobLeaseLost)
	require.NoError(t, repo.CompleteJob(ctx, job.ID, "worker-b", second.LeaseEpoch, now.Add(3*time.Minute+time.Second)))
}

func TestGroupJobCancelInvalidatesLeaseEpochAndSerialKeyClaimIsAtomic(t *testing.T) {
	ctx := context.Background()
	repo := openRequirementRepoForLeaseTest(t)
	now := time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC)
	first := queuedLeaseJob("job-1", "same-key", now)
	second := queuedLeaseJob("job-2", "same-key", now)
	require.NoError(t, repo.EnqueueJob(ctx, first))
	require.NoError(t, repo.EnqueueJob(ctx, second))

	claimed, err := repo.ClaimJob(ctx, first.ID, "worker-a", now, now.Add(time.Minute))
	require.NoError(t, err)
	require.True(t, claimed)
	claimed, err = repo.ClaimJob(ctx, second.ID, "worker-b", now, now.Add(time.Minute))
	require.NoError(t, err)
	require.False(t, claimed, "a live job must block another job with the same SerialKey")

	record, err := repo.GetJob(ctx, first.ID)
	require.NoError(t, err)
	require.NoError(t, repo.CancelQueuedJobsForRequirement(ctx, first.RequirementID, now.Add(5*time.Second)))
	require.ErrorIs(t, repo.AssertJobLease(ctx, first.ID, "worker-a", record.LeaseEpoch, now.Add(6*time.Second)), ErrJobLeaseLost)
	require.ErrorIs(t, repo.CompleteJob(ctx, first.ID, "worker-a", record.LeaseEpoch, now.Add(6*time.Second)), ErrJobLeaseLost)
}

func TestFailOrRetryJobRequiresCurrentUnexpiredEpoch(t *testing.T) {
	ctx := context.Background()
	repo := openRequirementRepoForLeaseTest(t)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	job := queuedLeaseJob("job-1", "key", now)
	require.NoError(t, repo.EnqueueJob(ctx, job))
	claimed, err := repo.ClaimJob(ctx, job.ID, "worker-a", now, now.Add(time.Minute))
	require.NoError(t, err)
	require.True(t, claimed)
	current, err := repo.GetJob(ctx, job.ID)
	require.NoError(t, err)

	_, err = repo.FailOrRetryJob(ctx, job.ID, "worker-a", current.LeaseEpoch-1, now.Add(time.Second), time.Second, errors.New("stale failure"))
	require.ErrorIs(t, err, ErrJobLeaseLost)
	state, err := repo.FailOrRetryJob(ctx, job.ID, "worker-a", current.LeaseEpoch, now.Add(time.Second), time.Second, errors.New("transient"))
	require.NoError(t, err)
	require.Equal(t, "queued", state)
}
