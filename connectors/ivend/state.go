package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// EntityState tracks independent sync progress and high-watermark for one iVend table/entity.
// Because iVend modifies products, barcodes, prices, costs, and stock in separate tables,
// each entity advances its own watermark independently only after StockSlip acknowledges a batch.
type EntityState struct {
	BackfillDone bool      `json:"backfill_done"`
	CursorKey    string    `json:"cursor_key,omitempty"` // keyset resume cursor during initial backfill
	Watermark    time.Time `json:"watermark,omitempty"`  // highest acknowledged Modified timestamp
	LastRunAt    time.Time `json:"last_run_at,omitempty"`
	TotalSent       int       `json:"total_sent"`
	TotalCreated    int       `json:"total_created"`
	TotalUpdated    int       `json:"total_updated"`
	TotalReject     int       `json:"total_rejected"`
	LastError       string    `json:"last_error,omitempty"`
	SampleRejection string    `json:"sample_rejection,omitempty"`
}

// SyncState persists all entity watermarks atomically to disk.
type SyncState struct {
	mu             sync.Mutex             `json:"-"`
	path           string                 `json:"-"`
	Entities       map[string]EntityState `json:"entities"`
	LastFullResync time.Time              `json:"last_full_resync,omitempty"`
	LastSyncAt     time.Time              `json:"last_sync_at,omitempty"`
	LastSyncStatus string                 `json:"last_sync_status,omitempty"`
}

func LoadState(path string) (*SyncState, error) {
	st := &SyncState{
		path:     path,
		Entities: map[string]EntityState{},
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return st, nil
		}
		return nil, err
	}
	if err := json.Unmarshal(data, st); err != nil {
		return nil, err
	}
	if st.Entities == nil {
		st.Entities = map[string]EntityState{}
	}
	return st, nil
}

func (s *SyncState) Get(entity string) EntityState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Entities[entity]
}

func (s *SyncState) Update(entity string, fn func(*EntityState)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	es := s.Entities[entity]
	fn(&es)
	s.Entities[entity] = es
	return s.saveLocked()
}

func (s *SyncState) SetLastSync(status string, full bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	s.LastSyncAt = now
	s.LastSyncStatus = status
	if full {
		s.LastFullResync = now
	}
	return s.saveLocked()
}

func (s *SyncState) ResetBackfill() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, es := range s.Entities {
		es.BackfillDone = false
		es.CursorKey = ""
		es.Watermark = time.Time{}
		es.TotalSent = 0
		es.TotalCreated = 0
		es.TotalUpdated = 0
		es.TotalReject = 0
		es.LastError = ""
		es.SampleRejection = ""
		s.Entities[k] = es
	}
	return s.saveLocked()
}

func (s *SyncState) Snapshot() map[string]EntityState {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]EntityState, len(s.Entities))
	for k, v := range s.Entities {
		out[k] = v
	}
	return out
}

func (s *SyncState) saveLocked() error {
	if s.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil && filepath.Dir(s.path) != "." {
		return err
	}
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
