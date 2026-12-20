package idempotency

import (
	"errors"
	"fmt"
	"github.com/aicouncil/aicouncil/internal/storage/sqlite"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"gorm.io/gorm"
	"sync"

	runnerv1 "github.com/aicouncil/aicouncil/internal/runner/rpc/generated"
)

var ErrInProgress = errors.New("request already in progress")

type Store struct {
	mu      sync.Mutex
	running map[string]struct{}
	done    map[string]*runnerv1.ExecuteApprovedPlanResponse
	db      *gorm.DB
}

func New() *Store {
	return &Store{running: map[string]struct{}{}, done: map[string]*runnerv1.ExecuteApprovedPlanResponse{}}
}
func NewWithDB(db *gorm.DB) *Store { s := New(); s.db = db; return s }
func (s *Store) Get(id string) (*runnerv1.ExecuteApprovedPlanResponse, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.done[id]
	if !ok && s.db != nil {
		var rec sqlite.ExecutionRecord
		if err := s.db.First(&rec, "request_id = ?", id).Error; err == nil && rec.Status != "running" {
			v = decodeResponse(rec.ResponseJSON)
			if v != nil {
				s.done[id] = v
				ok = true
			}
		}
	}
	if ok {
		return proto.Clone(v).(*runnerv1.ExecuteApprovedPlanResponse), true
	}
	return nil, false
}
func (s *Store) Begin(id string) (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.done[id]; ok {
		return func() {}, nil
	}
	if _, ok := s.running[id]; ok {
		return nil, ErrInProgress
	}
	if s.db != nil {
		var rec sqlite.ExecutionRecord
		err := s.db.First(&rec, "request_id = ?", id).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		if err == nil {
			if rec.Status == "running" {
				return nil, ErrInProgress
			}
			if v := decodeResponse(rec.ResponseJSON); v != nil {
				s.done[id] = v
				return func() {}, nil
			}
		}
		if err := s.db.Create(&sqlite.ExecutionRecord{RequestID: id, Status: "running", ResponseJSON: []byte("{}")}).Error; err != nil {
			// Another process may have won the insert race.
			if s.db.First(&rec, "request_id = ?", id).Error == nil && rec.Status == "running" {
				return nil, ErrInProgress
			}
			return nil, err
		}
	}
	s.running[id] = struct{}{}
	return func() { s.mu.Lock(); delete(s.running, id); s.mu.Unlock() }, nil
}
func (s *Store) Complete(id string, response *runnerv1.ExecuteApprovedPlanResponse) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		raw, err := protojson.Marshal(response)
		if err != nil {
			return err
		}
		if err := s.db.Save(&sqlite.ExecutionRecord{RequestID: id, Status: "complete", ResponseJSON: raw}).Error; err != nil {
			return err
		}
	}
	delete(s.running, id)
	s.done[id] = proto.Clone(response).(*runnerv1.ExecuteApprovedPlanResponse)
	return nil
}

// RecoverInterrupted is called only at startup while holding AcquireOwner's
// exclusive process lock, before serving requests. It never replays side effects.
func (s *Store) RecoverInterrupted() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.running) != 0 {
		return ErrInProgress
	}
	if s.db == nil {
		return errors.New("recovery requires a persistent store")
	}
	return s.db.Transaction(func(tx *gorm.DB) error {
		var rows []sqlite.ExecutionRecord
		if err := tx.Where("status = ?", "running").Find(&rows).Error; err != nil {
			return err
		}
		for _, row := range rows {
			raw, err := protojson.Marshal(&runnerv1.ExecuteApprovedPlanResponse{RequestId: row.RequestID, Status: "FAILED", ErrorCode: "runner_interrupted"})
			if err != nil {
				return err
			}
			if err := tx.Model(&sqlite.ExecutionRecord{}).Where("request_id = ? AND status = ?", row.RequestID, "running").Updates(map[string]any{"status": "complete", "response_json": raw}).Error; err != nil {
				return fmt.Errorf("recover interrupted execution: %w", err)
			}
		}
		return nil
	})
}

func decodeResponse(raw []byte) *runnerv1.ExecuteApprovedPlanResponse {
	v := &runnerv1.ExecuteApprovedPlanResponse{}
	if protojson.Unmarshal(raw, v) != nil || v.RequestId == "" {
		return nil
	}
	return v
}
