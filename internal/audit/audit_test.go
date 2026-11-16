package audit

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Wali05/recoverylab/internal/config"
	"github.com/Wali05/recoverylab/internal/fixture"
)

func base(url string) config.Config {
	delta := int64(1)
	return config.Config{
		Name:    "orders",
		Timeout: "8s",
		Request: config.Request{Method: "POST", URL: url + "/operations", Headers: map[string]string{"Idempotency-Key": "k-{{run_id}}"}, Body: json.RawMessage(`{"amount":1}`)},
		Observe: config.Observation{URL: url + "/state", Pointer: "/count", ExpectedDelta: &delta},
	}
}

func TestPlanCarriesOnlyMatchingSettings(t *testing.T) {
	c := base("http://127.0.0.1:8080")
	c.Scenario = "concurrent-duplicates"
	c.Concurrency = 8
	c.ConcurrentResponse = &config.ConcurrentResponse{AllowedStatuses: []int{201, 409}}
	c.RetryResponse = &config.RetryResponse{SameJSONPointers: []string{"/id"}}
	steps := Plan(c, 3)
	if len(steps) != 5 {
		t.Fatalf("got %d steps", len(steps))
	}
	lost, timeout, burst, reuse, crash := steps[0], steps[1], steps[2], steps[3], steps[4]
	if timeout.Scenario != config.ClientTimeout || timeout.SkipReason != "" || timeout.Config.RetryResponse != nil || timeout.Config.Concurrency != 0 {
		t.Errorf("client-timeout step has no first reply to compare: %+v", timeout)
	}
	if lost.SkipReason != "" || lost.Config.Concurrency != 0 || lost.Config.ConcurrentResponse != nil || lost.Config.RetryResponse == nil {
		t.Errorf("lost-response step: %+v", lost)
	}
	if burst.SkipReason != "" || burst.Runs != 3 || burst.Config.Workers() != 8 || burst.Config.RetryResponse != nil {
		t.Errorf("concurrent step: %+v", burst)
	}
	if reuse.SkipReason != "" || string(reuse.Config.ChangedBody) != `{"amount":2}` || reuse.Note != "changed /amount from 1 to 2" {
		t.Errorf("key-reuse step: %+v", reuse)
	}
	if !strings.Contains(crash.SkipReason, `"service"`) {
		t.Errorf("crash step should need a service: %+v", crash)
	}

	c.Request.Headers = nil
	if reuse := Plan(c, 1)[3]; !strings.Contains(reuse.SkipReason, "Idempotency-Key") {
		t.Errorf("key reuse without a key: %+v", reuse)
	}
	c.Request.Headers = map[string]string{"idempotency-key": "x"}
	c.Service = &config.Service{Command: []string{"svc"}, ReadyURL: "http://127.0.0.1:8080/health"}
	steps = Plan(c, 1)
	if steps[3].SkipReason != "" || steps[4].SkipReason != "" || steps[4].Config.RetryResponse == nil {
		t.Errorf("service and lowercase key header should enable every step: %+v", steps)
	}
	// Published APIs don't agree on the header's name, or even that it is
	// a header: Square, for one, carries the key in the body.
	for _, headers := range []map[string]string{{"X-Idempotency-Key": "x"}, {"PayPal-Request-Id": "x"}, {"Cko-Idempotency-Key": "x"}} {
		c.Request.Headers = headers
		if reuse := Plan(c, 1)[3]; reuse.SkipReason != "" {
			t.Errorf("%v should count as a key: %s", headers, reuse.SkipReason)
		}
	}
	c.Request.Headers = nil
	c.Request.Body = json.RawMessage(`{"amount":1,"idempotency_key":"k-{{run_id}}"}`)
	if reuse := Plan(c, 1)[3]; reuse.SkipReason != "" || string(reuse.Config.ChangedBody) != `{"amount":2,"idempotency_key":"k-{{run_id}}"}` {
		t.Errorf("a key in the body should be reused unchanged: %+v", reuse)
	}
	c.Request.Body = json.RawMessage(`{"idempotency_key":"only-{{run_id}}"}`)
	if reuse := Plan(c, 1)[3]; reuse.SkipReason == "" {
		t.Errorf("a body with nothing but its key has nothing to change: %+v", reuse)
	}
}

func TestChangeBodyMakesARealChange(t *testing.T) {
	for _, test := range []struct{ body, want, note string }{
		{`{"sku":"book","quantity":1}`, `{"quantity":2,"sku":"book"}`, "/quantity from 1 to 2"},
		{`{"price":9.5}`, `{"price":10.5}`, "/price from 9.5 to 10.5"},
		{`{"id":"{{run_id}}","sku":"book"}`, `{"id":"{{run_id}}","sku":"book-changed"}`, `/sku from "book" to "book-changed"`},
		{`{"items":[{"gift":false}]}`, `{"items":[{"gift":true}]}`, "/items/0/gift from false to true"},
		{`{"a/b":{"n":0}}`, `{"a/b":{"n":1}}`, "/a~1b/n from 0 to 1"},
		{`{"id":"{{run_id}}","flag":false}`, `{"flag":true,"id":"{{run_id}}"}`, "/flag from false to true"},
		{`{"email":"a+{{run_id}}@example.com"}`, `{"email":"changed-a+{{run_id}}@example.com"}`, `/email from "a+{{run_id}}@example.com" to "changed-a+{{run_id}}@example.com"`},
	} {
		changed, note, err := ChangeBody(json.RawMessage(test.body))
		if err != nil || string(changed) != test.want || !strings.HasSuffix(note, test.note) {
			t.Errorf("%s: got %s, %q, %v", test.body, changed, note, err)
		}
	}
	for _, body := range []string{"", `{}`, `[]`, `null`} {
		if _, _, err := ChangeBody(json.RawMessage(body)); err == nil {
			t.Errorf("%q: expected an error asking for changed_body", body)
		}
	}
}

func TestAuditAgainstFixtures(t *testing.T) {
	for _, test := range []struct {
		mode, status string
		want         map[string]string
	}{
		{"correct", "PASS", map[string]string{"lost-response": "PASS", "client-timeout": "PASS", "concurrent-duplicates": "PASS", "key-reuse": "PASS", "crash-after-ack": "SKIPPED"}},
		{"duplicate-bug", "VIOLATION", map[string]string{"lost-response": "VIOLATION", "client-timeout": "VIOLATION", "concurrent-duplicates": "VIOLATION", "key-reuse": "VIOLATION", "crash-after-ack": "SKIPPED"}},
		// Only hanging up mid-request exposes a handler that saves the
		// effect, then loses the key when the request is cancelled.
		{"abort-bug", "VIOLATION", map[string]string{"lost-response": "PASS", "client-timeout": "VIOLATION", "concurrent-duplicates": "PASS", "key-reuse": "VIOLATION", "crash-after-ack": "SKIPPED"}},
	} {
		t.Run(test.mode, func(t *testing.T) {
			handler, err := fixture.New(test.mode, filepath.Join(t.TempDir(), "journal.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(handler)
			defer server.Close()
			c := base(server.URL)
			var streamed int
			report := Run(context.Background(), c, Plan(c, 2), func(Result) { streamed++ })
			if report.Status != test.status || streamed != 5 || report.Skipped != 1 {
				t.Fatalf("got %s with %d results and %d skipped", report.Status, streamed, report.Skipped)
			}
			for _, r := range report.Results {
				if r.Status != test.want[r.Scenario] {
					t.Errorf("%s: got %s, want %s", r.Scenario, r.Status, test.want[r.Scenario])
				}
				if r.Status != "SKIPPED" && (r.Diagnosis == nil || r.Diagnosis.Summary == "") {
					t.Errorf("%s has no diagnosis", r.Scenario)
				}
			}
			if burst := report.Results[2]; burst.Runs != 2 || len(burst.Reports) != 2 {
				t.Errorf("bursts were not repeated: %+v", burst)
			}
		})
	}
}

func TestCombineKeepsTheWorstStatus(t *testing.T) {
	s := Combine([]Report{{Status: "PASS", Held: 3, Skipped: 1}, {Status: "ERROR", Held: 2, Errors: 1}, {Status: "VIOLATION", Held: 1, Violations: 2}})
	if s.Status != "VIOLATION" || s.Endpoints != 3 || s.Held != 6 || s.Ran() != 9 || s.Skipped != 1 {
		t.Fatalf("unexpected suite: %+v", s)
	}
	if s := Combine([]Report{{Status: "PASS"}, {Status: "ERROR", Errors: 1}}); s.Status != "ERROR" {
		t.Fatalf("errors without violations: %+v", s)
	}
}

func TestPlanTurnsOnResponseChecks(t *testing.T) {
	steps := Plan(base("http://127.0.0.1:8080"), 1)
	if r := steps[0].Config.RetryResponse; r == nil || !r.CompareIDs {
		t.Errorf("lost-response should compare IDs: %+v", r)
	}
	if r := steps[2].Config.ConcurrentResponse; r == nil || !r.NoServerErrors {
		t.Errorf("bursts should reject server errors: %+v", r)
	}
	declared := base("http://127.0.0.1:8080")
	declared.RetryResponse = &config.RetryResponse{SameJSONPointers: []string{"/order_id"}}
	declared.ConcurrentResponse = &config.ConcurrentResponse{AllowedStatuses: []int{201, 409, 500}}
	steps = Plan(declared, 1)
	if r := steps[0].Config.RetryResponse; r.CompareIDs || r.SameJSONPointers[0] != "/order_id" {
		t.Errorf("declared pointers should win: %+v", r)
	}
	if r := steps[2].Config.ConcurrentResponse; r.NoServerErrors {
		t.Errorf("a declared status list should win: %+v", r)
	}
	// With no declared code, an audit accepts the rejections real APIs use.
	if r := Plan(base("http://127.0.0.1:8080"), 1)[3].Config; r.ReuseResponse == nil || len(r.ReuseStatuses()) != 3 {
		t.Errorf("key reuse should accept 400, 409, and 422: %+v", r.ReuseResponse)
	}
	declared.ExpectedReuseStatus = 409
	declared.RetryResponse = &config.RetryResponse{AllowedStatuses: []int{409}, SameJSONPointers: []string{"/order_id"}}
	steps = Plan(declared, 1)
	if r := steps[3].Config; r.ReuseResponse != nil || r.ReuseStatus() != 409 {
		t.Errorf("a declared reuse status should win: %+v", r)
	}
	if r := steps[1].Config.RetryResponse; r == nil || len(r.AllowedStatuses) != 1 || len(r.SameJSONPointers) != 0 || steps[1].SkipReason != "" {
		t.Errorf("client-timeout keeps only the allowed statuses: %+v %s", r, steps[1].SkipReason)
	}
}
