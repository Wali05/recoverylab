package fixture

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

type entry struct {
	Key         string `json:"key"`
	Fingerprint string `json:"fingerprint,omitempty"`
}

type store struct {
	mu      sync.Mutex
	journal string
	keys    map[string]string
	count   int64
	order   []string
}

func openStore(path string) (*store, error) {
	s := &store{journal: path, keys: map[string]string{}}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		var e entry
		if err := json.Unmarshal(scanner.Bytes(), &e); err != nil {
			return nil, fmt.Errorf("read journal: %w", err)
		}
		s.count++
		s.keys[e.Key] = e.Fingerprint
		s.order = append(s.order, e.Key)
	}
	return s, scanner.Err()
}

func (s *store) add(key string, deduplicate bool) (bool, error) {
	added, _, err := s.addWithFingerprint(key, "", deduplicate)
	return added, err
}

func (s *store) addWithFingerprint(key, fingerprint string, deduplicate bool) (bool, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if previous, exists := s.keys[key]; deduplicate && exists {
		return false, previous, nil
	}
	if err := os.MkdirAll(filepath.Dir(s.journal), 0755); err != nil {
		return false, "", err
	}
	f, err := os.OpenFile(s.journal, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return false, "", err
	}
	line, _ := json.Marshal(entry{Key: key, Fingerprint: fingerprint})
	line = append(line, '\n')
	count, err := f.Write(line)
	if err == nil && count != len(line) {
		err = fmt.Errorf("short journal write")
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return false, "", err
	}
	if closeErr != nil {
		return false, "", closeErr
	}
	s.count++
	s.keys[key] = fingerprint
	s.order = append(s.order, key)
	return true, "", nil
}

func (s *store) value() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.count
}

// list returns one item per journal entry, so a duplicate write shows up as
// a longer list, just like a real collection endpoint.
func (s *store) list() []map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := make([]map[string]string, len(s.order))
	for i, key := range s.order {
		items[i] = map[string]string{"operation_id": key}
	}
	return items
}

func (s *store) has(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, exists := s.keys[key]
	return exists
}

// Modes lists the fixture's behaviors. Every mode but "correct" has one
// deliberate bug that one scenario is meant to catch.
var Modes = []string{"correct", "duplicate-bug", "race-bug", "abort-bug", "early-ack-bug", "replay-bug", "repair-after-crash-bug"}

// New returns a tiny persistent HTTP service used for executable demonstrations.
// The bug modes are intentional and must never be used as production examples.
func New(mode, journal string) (http.Handler, error) {
	if !slices.Contains(Modes, mode) {
		return nil, fmt.Errorf("unknown fixture mode %q; use one of %s", mode, strings.Join(Modes, ", "))
	}
	s, err := openStore(journal)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/state", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]int64{"count": s.value()})
	})
	mux.HandleFunc("/openapi.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(openAPI))
	})
	mux.HandleFunc("/operations", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(s.list())
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		key := r.Header.Get("Idempotency-Key")
		if key == "" {
			http.Error(w, "Idempotency-Key required", http.StatusBadRequest)
			return
		}
		writeOperation := func(status int, id string) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]string{"operation_id": id})
		}
		if mode == "correct" {
			body, err := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
			if err != nil {
				http.Error(w, "request body failed", http.StatusBadRequest)
				return
			}
			if len(body) > 1<<20 {
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			digest := sha256.Sum256(body)
			fingerprint := hex.EncodeToString(digest[:])
			added, previous, err := s.addWithFingerprint(key, fingerprint, true)
			if err != nil {
				http.Error(w, "journal write failed", http.StatusInternalServerError)
				return
			}
			if !added {
				if previous != "" && previous != fingerprint {
					http.Error(w, "Idempotency-Key used with a different body", http.StatusUnprocessableEntity)
					return
				}
				// Stripe marks a stored reply the same way, so a client can
				// tell a replay from a first-time success.
				w.Header().Set("Idempotent-Replayed", "true")
				writeOperation(http.StatusOK, key)
				return
			}
			writeOperation(http.StatusCreated, key)
			return
		}
		if mode == "abort-bug" {
			// The effect and the key are written in two steps, and the
			// second step gives up when the client is gone, the way a
			// handler does when it passes the request context to its
			// second database call. The effect stays; the key is never
			// recorded, so the retry runs the write again.
			_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 1<<20))
			if s.has(key) {
				writeOperation(http.StatusOK, key)
				return
			}
			select {
			case <-r.Context().Done():
				_, _ = s.add("abandoned:"+key, false)
				return
			case <-time.After(250 * time.Millisecond):
			}
			if _, err := s.add(key, true); err != nil {
				http.Error(w, "journal write failed", http.StatusInternalServerError)
				return
			}
			writeOperation(http.StatusCreated, key)
			return
		}
		if mode == "repair-after-crash-bug" {
			marker := journal + ".ack"
			if _, err := os.Stat(marker); errors.Is(err, os.ErrNotExist) {
				if err := os.MkdirAll(filepath.Dir(marker), 0755); err != nil {
					http.Error(w, "marker directory failed", http.StatusInternalServerError)
					return
				}
				if err := os.WriteFile(marker, []byte("acknowledged"), 0600); err != nil {
					http.Error(w, "marker write failed", http.StatusInternalServerError)
					return
				}
				writeOperation(http.StatusCreated, key)
				return
			} else if err != nil {
				http.Error(w, "marker read failed", http.StatusInternalServerError)
				return
			}
		}
		if mode == "early-ack-bug" {
			go func() {
				time.Sleep(5 * time.Second)
				_, _ = s.add(key, true)
			}()
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte("accepted before durable write"))
			return
		}
		if mode == "race-bug" {
			if s.has(key) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("already applied"))
				return
			}
			// Deliberately split the check and write to expose a race under overlap.
			time.Sleep(100 * time.Millisecond)
			if _, err := s.add(key, false); err != nil {
				http.Error(w, "journal write failed", http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte("applied"))
			return
		}
		added, err := s.add(key, mode == "replay-bug" || mode == "repair-after-crash-bug")
		if err != nil {
			http.Error(w, "journal write failed", http.StatusInternalServerError)
			return
		}
		if !added {
			if mode == "replay-bug" || mode == "repair-after-crash-bug" {
				id := key
				if mode == "replay-bug" {
					id += "-changed"
				}
				writeOperation(http.StatusOK, id)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("already applied"))
			return
		}
		if mode == "replay-bug" || mode == "repair-after-crash-bug" {
			writeOperation(http.StatusCreated, key)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("applied"))
	})
	return mux, nil
}

// openAPI describes the fixture the way FastAPI or springdoc would describe a
// real service, so "recoverylab discover" has something to read in the demo.
const openAPI = `{
  "openapi": "3.0.3",
  "info": { "title": "RecoveryLab fixture", "version": "1" },
  "paths": {
    "/operations": {
      "get": {
        "summary": "List operations",
        "responses": { "200": { "description": "Every recorded operation", "content": { "application/json": { "schema": { "type": "array", "items": { "$ref": "#/components/schemas/Operation" } } } } } }
      },
      "post": {
        "summary": "Record an operation",
        "parameters": [ { "name": "Idempotency-Key", "in": "header", "required": true, "schema": { "type": "string" } } ],
        "requestBody": { "required": true, "content": { "application/json": { "schema": { "$ref": "#/components/schemas/NewOperation" } } } },
        "responses": { "201": { "description": "Recorded", "content": { "application/json": { "schema": { "$ref": "#/components/schemas/Operation" } } } } }
      }
    },
    "/state": {
      "get": { "responses": { "200": { "description": "Count", "content": { "application/json": { "schema": { "type": "object", "properties": { "count": { "type": "integer" } } } } } } } }
    }
  },
  "components": {
    "schemas": {
      "NewOperation": { "type": "object", "required": ["amount"], "properties": { "amount": { "type": "integer", "minimum": 1 }, "note": { "type": "string" } } },
      "Operation": { "type": "object", "properties": { "operation_id": { "type": "string" } } }
    }
  }
}`
