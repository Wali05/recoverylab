package fixture

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func post(t *testing.T, url, key, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url+"/operations", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

func TestCorrectModeFollowsTheKeyContract(t *testing.T) {
	journal := filepath.Join(t.TempDir(), "journal.jsonl")
	handler, err := New("correct", journal)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()

	if resp := post(t, server.URL, "", `{"amount":1}`); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("a missing key should be 400, got %d", resp.StatusCode)
	}
	if resp := post(t, server.URL, "a", `{"amount":1}`); resp.StatusCode != http.StatusCreated || resp.Header.Get("Idempotent-Replayed") != "" {
		t.Errorf("first use should be a fresh 201, got %d", resp.StatusCode)
	}
	if resp := post(t, server.URL, "a", `{"amount":1}`); resp.StatusCode != http.StatusOK || resp.Header.Get("Idempotent-Replayed") != "true" {
		t.Errorf("a repeat should be marked as a replay, got %d", resp.StatusCode)
	}
	if resp := post(t, server.URL, "a", `{"amount":2}`); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("a changed body should be 422, got %d", resp.StatusCode)
	}

	// A restart reads the journal back, so the key is still known.
	reopened, err := New("correct", journal)
	if err != nil {
		t.Fatal(err)
	}
	restarted := httptest.NewServer(reopened)
	defer restarted.Close()
	if resp := post(t, restarted.URL, "a", `{"amount":1}`); resp.StatusCode != http.StatusOK {
		t.Errorf("the key should survive a restart, got %d", resp.StatusCode)
	}
	data, err := os.ReadFile(journal)
	if err != nil || strings.Count(string(data), "\n") != 1 {
		t.Errorf("journal should hold one write: %q %v", data, err)
	}
}

func TestEveryModeStarts(t *testing.T) {
	for _, mode := range Modes {
		if _, err := New(mode, filepath.Join(t.TempDir(), "journal.jsonl")); err != nil {
			t.Errorf("%s: %v", mode, err)
		}
	}
	if _, err := New("nope", filepath.Join(t.TempDir(), "journal.jsonl")); err == nil || !strings.Contains(err.Error(), "abort-bug") {
		t.Errorf("an unknown mode should list the real ones: %v", err)
	}
}
