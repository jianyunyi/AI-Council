package idempotency

import (
	"errors"
	"sync"
	"time"

	runnerv1 "github.com/aicouncil/aicouncil/internal/runner/rpc/generated"
	"github.com/aicouncil/aicouncil/internal/storage/sqlite"
	"google.golang.org/protobuf/encoding/protojson"
	"gorm.io/gorm"
)

var (
	ErrInProgress      = errors.New("request already in progress")
	ErrRequestMismatch = errors.New("request id is bound to another approval or a legacy execution")
	ErrNonceUsed       = errors.New("approval nonce already used")
)

type Store struct {
	mu       sync.Mutex
	running  map[string]string
	done     map[string]*runnerv1.ExecuteApprovedPlanResponse
	bindings map[string]string
	nonces   map[string]struct{}
	db       *gorm.DB
}

func New() *Store {
	return &Store{running: map[string]string{}, done: map[string]*runnerv1.ExecuteApprovedPlanResponse{}, bindings: map[string]string{}, nonces: map[string]struct{}{}}
}
func NewWithDB(db *gorm.DB) *Store { s := New(); s.db = db; return s }

// RecoverInterrupted requires exclusive ownership of the Runner DB at startup.
// A crashed execution may have produced external side effects: record a terminal
// uncertain result and NEVER automatically execute that request again.
func (s *Store) RecoverInterrupted() error {
	if s.db == nil {
		return nil
	}
	var stale []sqlite.ExecutionRecord
	if err := s.db.Where("status = ?", "running").Find(&stale).Error; err != nil {
		return err
	}
	for _, rec := range stale {
		response := &runnerv1.ExecuteApprovedPlanResponse{RequestId: rec.RequestID, Status: "FAILED", ErrorCode: "runner_interrupted"}
		raw, err := protojson.Marshal(response)
		if err != nil {
			return err
		}
		if err := s.db.Model(&sqlite.ExecutionRecord{}).Where("request_id = ? AND status = ?", rec.RequestID, "running").Updates(map[string]any{"status": "complete", "response_json": raw, "updated_at": time.Now().UTC()}).Error; err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Get(id string) (*runnerv1.ExecuteApprovedPlanResponse, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.done[id]; ok {
		return v, true
	}
	if s.db != nil {
		var rec sqlite.ExecutionRecord
		if err := s.db.First(&rec, "request_id = ?", id).Error; err == nil && rec.Status == "complete" {
			if v := decodeResponse(rec.ResponseJSON); v != nil {
				s.done[id], s.bindings[id] = v, rec.RequestSignature
				return v, true
			}
		}
	}
	return nil, false
}

// GetApproved returns only a result bound to the already verified HMAC. Expiry
// limits NEW execution, not retrieval of an existing result for the same request.
func (s *Store) GetApproved(id, signature string) (*runnerv1.ExecuteApprovedPlanResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getApproved(id, signature)
}
func (s *Store) getApproved(id, signature string) (*runnerv1.ExecuteApprovedPlanResponse, error) {
	if binding, ok := s.bindings[id]; ok && (signature == "" || binding != signature) {
		return nil, ErrRequestMismatch
	}
	if v, ok := s.done[id]; ok {
		return v, nil
	}
	if s.db == nil {
		return nil, nil
	}
	var rec sqlite.ExecutionRecord
	err := s.db.First(&rec, "request_id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if signature == "" || rec.RequestSignature != signature {
		return nil, ErrRequestMismatch
	}
	if rec.Status == "running" {
		return nil, nil
	}
	v := decodeResponse(rec.ResponseJSON)
	if rec.Status != "complete" || v == nil {
		return nil, errors.New("invalid persisted execution result")
	}
	s.done[id], s.bindings[id] = v, signature
	return v, nil
}

// Claim atomically reserves the request AND its one-time nonce before any side
// effect. A retry either gets the saved response, reports in-progress, or claims
// a new execution. It can never mistake a completed insert race for permission
// to execute again. The caller must verify the HMAC and expiry first.
func (s *Store) Claim(id, signature, nonce string) (*runnerv1.ExecuteApprovedPlanResponse, func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if signature == "" || nonce == "" {
		return nil, nil, ErrRequestMismatch
	}
	if saved, err := s.getApproved(id, signature); saved != nil || err != nil {
		return saved, nil, err
	}
	if binding, ok := s.running[id]; ok {
		if binding != signature {
			return nil, nil, ErrRequestMismatch
		}
		return nil, nil, ErrInProgress
	}
	if _, ok := s.nonces[nonce]; ok {
		return nil, nil, ErrNonceUsed
	}
	var saved *runnerv1.ExecuteApprovedPlanResponse
	if s.db != nil {
		err := s.db.Transaction(func(tx *gorm.DB) error {
			var rec sqlite.ExecutionRecord
			err := tx.First(&rec, "request_id = ?", id).Error
			if err == nil {
				if rec.RequestSignature != signature {
					return ErrRequestMismatch
				}
				if rec.Status == "running" {
					return ErrInProgress
				}
				saved = decodeResponse(rec.ResponseJSON)
				if rec.Status != "complete" || saved == nil {
					return errors.New("invalid persisted execution result")
				}
				return nil
			}
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			if err := tx.Create(&sqlite.ExecutionRecord{RequestID: id, RequestSignature: signature, Status: "running", ResponseJSON: []byte("{}")}).Error; err != nil {
				return err
			}
			// A nonce reservation failure rolls back the request reservation too.
			var used int64
			if err := tx.Model(&sqlite.ApprovalNonceRecord{}).Where("nonce = ?", nonce).Count(&used).Error; err != nil {
				return err
			}
			if used != 0 {
				return ErrNonceUsed
			}
			return tx.Create(&sqlite.ApprovalNonceRecord{Nonce: nonce, ConsumedAt: time.Now().UTC()}).Error
		})
		if err != nil {
			return nil, nil, err
		}
		if saved != nil {
			s.done[id], s.bindings[id] = saved, signature
			return saved, nil, nil
		}
	}
	s.running[id], s.bindings[id] = signature, signature
	s.nonces[nonce] = struct{}{}
	return nil, func() { s.mu.Lock(); delete(s.running, id); s.mu.Unlock() }, nil
}

func (s *Store) Complete(id string, response *runnerv1.ExecuteApprovedPlanResponse) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		raw, err := protojson.Marshal(response)
		if err != nil {
			return err
		}
		result := s.db.Model(&sqlite.ExecutionRecord{}).Where("request_id = ? AND status = ?", id, "running").Updates(map[string]any{"status": "complete", "response_json": raw, "updated_at": time.Now().UTC()})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return errors.New("execution reservation is no longer running")
		}
	}
	delete(s.running, id)
	s.done[id] = response
	return nil
}

func decodeResponse(raw []byte) *runnerv1.ExecuteApprovedPlanResponse {
	v := &runnerv1.ExecuteApprovedPlanResponse{}
	if protojson.Unmarshal(raw, v) != nil || v.RequestId == "" {
		return nil
	}
	return v
}
