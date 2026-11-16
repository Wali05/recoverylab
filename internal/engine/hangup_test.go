package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wali05/recoverylab/internal/config"
	"github.com/Wali05/recoverylab/internal/fixture"
)

func TestClientTimeoutFindsWorkCutOffByADisconnect(t *testing.T) {
	for _, item := range []struct {
		mode, want string
		final      int64
	}{{"correct", "PASS", 1}, {"abort-bug", "VIOLATION", 2}, {"duplicate-bug", "VIOLATION", 2}} {
		t.Run(item.mode, func(t *testing.T) {
			handler, err := fixture.New(item.mode, filepath.Join(t.TempDir(), "journal.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(handler)
			defer server.Close()
			r := Run(context.Background(), scenario(server.URL, config.ClientTimeout, nil))
			if r.Status != item.want || !r.FaultInjected || r.Observed == nil || *r.Observed != item.final {
				t.Fatalf("got %s with %v observed: %s", r.Status, r.Observed, r.Error)
			}
			if len(r.Attempts) != 2 || r.Attempts[0].Kind != "abandoned" || r.Attempts[0].HTTPStatus != 0 || r.RetryResponse == nil || r.RetryResponse.Retries != 1 {
				t.Fatalf("expected one abandoned request and one retry: %+v", r.Attempts)
			}
		})
	}
}

// inFlight is a service that takes a while over each write and answers 409
// to a duplicate that arrives in the meantime, as the IETF draft describes.
// With stuck set, it never finishes a request whose client went away.
type inFlight struct {
	mu      sync.Mutex
	running map[string]bool
	done    map[string]bool
	stuck   bool
}

func (s *inFlight) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Method == http.MethodGet {
		_ = json.NewEncoder(w).Encode(map[string]int{"count": len(s.done)})
		return
	}
	key := r.Header.Get("Idempotency-Key")
	switch {
	case s.done[key]:
		w.WriteHeader(http.StatusOK)
	case s.running[key]:
		w.WriteHeader(http.StatusConflict)
	default:
		s.running[key] = true
		if s.stuck {
			return
		}
		time.AfterFunc(120*time.Millisecond, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.done[key] = true
		})
		w.WriteHeader(http.StatusAccepted)
	}
}

func TestClientTimeoutBacksOffWhileTheFirstRequestRuns(t *testing.T) {
	service := &inFlight{running: map[string]bool{}, done: map[string]bool{}}
	server := httptest.NewServer(service)
	defer server.Close()
	c := scenario(server.URL, config.ClientTimeout, nil)
	c.Observe.URL = server.URL + "/state"
	r := Run(context.Background(), c)
	if r.Status != "PASS" || r.RetryResponse == nil || r.RetryResponse.Retries < 2 || r.RetryResponse.RetryHTTPStatus != 200 {
		t.Fatalf("a 409 while in progress should be retried until it settles: %s %+v %s", r.Status, r.RetryResponse, r.Error)
	}

	// A contract that answers every duplicate with 409 has nothing to wait for.
	c.RetryResponse = &config.RetryResponse{AllowedStatuses: []int{200, 409}}
	c.Observe.ExpectedDelta = new(int64)
	r = Run(context.Background(), c)
	if r.RetryResponse == nil || r.RetryResponse.Retries != 1 || r.RetryResponse.RetryHTTPStatus != 409 || !r.RetryResponse.Passed {
		t.Fatalf("a declared 409 should end the retries: %+v %s", r.RetryResponse, r.Error)
	}
}

func TestClientTimeoutReportsAKeyLeftLocked(t *testing.T) {
	old := retryWaits
	retryWaits = []time.Duration{time.Millisecond, time.Millisecond}
	defer func() { retryWaits = old }()
	server := httptest.NewServer(&inFlight{running: map[string]bool{}, done: map[string]bool{}, stuck: true})
	defer server.Close()
	c := scenario(server.URL, config.ClientTimeout, nil)
	c.Observe.ExpectedDelta = new(int64)
	r := Run(context.Background(), c)
	if r.Status != "VIOLATION" || r.RetryResponse.Retries != 3 || !strings.Contains(r.Error, "retry returned HTTP 409") {
		t.Fatalf("a key that stays locked is a violation: %s %+v %s", r.Status, r.RetryResponse, r.Error)
	}
}

func TestClientTimeoutWaitsBeforeHangingUp(t *testing.T) {
	handler, err := fixture.New("correct", filepath.Join(t.TempDir(), "journal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	c := scenario(server.URL, config.ClientTimeout, nil)
	c.HangUpAfter = "60ms"
	r := Run(context.Background(), c)
	if r.Status != "PASS" || r.DurationMS < 60 || !strings.Contains(r.Events[1].Detail, "after 60ms") {
		t.Fatalf("hang_up_after should delay the disconnect: %s %dms %+v", r.Status, r.DurationMS, r.Events)
	}
}

func TestKeyReuseAcceptsSeveralRejectionCodes(t *testing.T) {
	for status, want := range map[int]string{400: "PASS", 409: "PASS", 403: "VIOLATION"} {
		first := true
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet:
				_, _ = w.Write([]byte(`{"count":0}`))
			case first:
				first = false
				w.WriteHeader(http.StatusCreated)
			default:
				w.WriteHeader(status)
			}
		}))
		c := scenario(server.URL, config.KeyReuse, nil)
		c.Request.Headers = map[string]string{"X-Idempotency-Key": "test-{{run_id}}"}
		c.ChangedBody = json.RawMessage(`{"amount":2}`)
		c.ReuseResponse = &config.ReuseResponse{AllowedStatuses: []int{400, 409, 422}}
		c.Observe.ExpectedDelta = new(int64)
		r := Run(context.Background(), c)
		server.Close()
		if r.Status != want || r.KeyReuseResponse == nil || r.KeyReuseResponse.ActualHTTPStatus != status || r.KeyReuseResponse.Expected() != "HTTP 400, 409, or 422" {
			t.Errorf("HTTP %d: got %s, want %s: %+v %s", status, r.Status, want, r.KeyReuseResponse, r.Error)
		}
	}
}
