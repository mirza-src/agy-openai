package session

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Record stores persisted agy conversation metadata for a client session.
type Record struct {
	ConversationID string `json:"conversation_id"`
	Cwd            string `json:"cwd"`
	UpdatedAt      int64  `json:"updated_at"`
}

// Store persists session records atomically on disk.
type Store struct {
	dir string
	mu  sync.Mutex
}

// NewStore creates a Store backed by dir/sessions.
func NewStore(stateDir string) *Store {
	return &Store{dir: filepath.Join(stateDir, "sessions")}
}

// Key hashes an arbitrary session identifier into a safe filename stem.
func Key(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:8])
}

func (s *Store) pathFor(key string) string {
	return filepath.Join(s.dir, key+".json")
}

// Get loads a session record; returns zero Record and false if absent.
func (s *Store) Get(key string) (Record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := os.ReadFile(s.pathFor(key))
	if err != nil {
		return Record{}, false
	}
	var rec Record
	if err := json.Unmarshal(data, &rec); err != nil {
		return Record{}, false
	}
	return rec, true
}

// Save writes a session record atomically.
func (s *Store) Save(key string, rec Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	if rec.UpdatedAt == 0 {
		rec.UpdatedAt = time.Now().Unix()
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	target := s.pathFor(key)
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, target)
}

// Delete removes any persisted session record for key.
func (s *Store) Delete(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	err := os.Remove(s.pathFor(key))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}
