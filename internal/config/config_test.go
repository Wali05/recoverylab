package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLoadStrictAndLocal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "case.json")
	good := `{"name":"sample","scenario":"lost-response","request":{"method":"POST","url":"http://127.0.0.1:8080/write","headers":{"Idempotency-Key":"{{run_id}}"}},"observe":{"url":"http://localhost:8080/state","pointer":"/count","expected_delta":1}}`
	if err := os.WriteFile(path, []byte(good), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	c.Resolve("abc123")
	if c.Request.Headers["Idempotency-Key"] != "abc123" {
		t.Fatal("run ID was not substituted")
	}
	c.Observe.Headers = map[string]string{"X-Read-Token": "key-{{run_id}}"}
	c.Resolve("abc123")
	if c.Observe.Headers["X-Read-Token"] != "key-abc123" {
		t.Fatal("run ID was not substituted in observation header")
	}
	for _, test := range []struct{ label, data, want string }{
		{"remote URL", strings.Replace(good, "127.0.0.1:8080/write", "example.com/write", 1), "only loopback"},
		{"unknown field", strings.Replace(good, `"name":"sample"`, `"name":"sample","surprise":true`, 1), "unknown field"},
		{"duplicate scenario", strings.Replace(good, `"scenario":"lost-response"`, `"scenario":"lost-response","scenario":"concurrent-duplicates"`, 1), "duplicate object member"},
		{"escaped duplicate name", strings.Replace(good, `"name":"sample"`, `"name":"sample","\u006eame":"other"`, 1), "duplicate object member"},
		{"duplicate nested setting", strings.Replace(good, `"method":"POST"`, `"method":"POST","method":"DELETE"`, 1), "duplicate object member"},
		{"duplicate request body key", strings.Replace(good, `"headers":{`, `"body":{"item":"book","item":"phone"},"headers":{`, 1), "duplicate object member"},
		{"missing delta", strings.Replace(good, `,"expected_delta":1`, ``, 1), "expected_delta"},
		{"trailing document", good + `{}`, "exactly one"},
	} {
		t.Run(test.label, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(test.data), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := Load(path)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("got %v, want %q", err, test.want)
			}
		})
	}
}

func TestJSONPointerSyntax(t *testing.T) {
	for _, pointer := range []string{"", "/count", "/a~1b/~0key", "/"} {
		if !ValidJSONPointer(pointer) {
			t.Errorf("rejected valid pointer %q", pointer)
		}
	}
	for _, pointer := range []string{"count", "/bad~", "/bad~2", "/bad~~0"} {
		if ValidJSONPointer(pointer) {
			t.Errorf("accepted invalid pointer %q", pointer)
		}
	}
}

func TestMultipleChecksValidation(t *testing.T) {
	delta := int64(1)
	c := Config{
		Name: "multi", Scenario: "lost-response",
		Request: Request{Method: "POST", URL: "http://127.0.0.1:8080/write"},
		Checks: []Observation{
			{Name: "orders", URL: "http://127.0.0.1:8080/state", Pointer: "/orders", ExpectedDelta: &delta},
			{Name: "charges", URL: "http://127.0.0.1:8080/state", Pointer: "/charges", ExpectedDelta: &delta},
		},
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.Checks[1].Name = "orders"
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "duplicate check name") {
		t.Fatalf("duplicate name: got %v", err)
	}
	c.Checks[1].Name = "charges"
	c.Checks[1].Measure = "size"
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "value or length") {
		t.Fatalf("unknown measure: got %v", err)
	}
	c.Checks[1].Measure = MeasureLength
	if err := c.Validate(); err != nil {
		t.Fatalf("length measure: %v", err)
	}
	c.Observe = c.Checks[0]
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "either observe or checks") {
		t.Fatalf("mixed observation modes: got %v", err)
	}
}

func TestLoadMultipleChecksJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "checks.json")
	data := `{"name":"multi","scenario":"lost-response","request":{"method":"POST","url":"http://127.0.0.1:8080/write"},"checks":[{"name":"orders","url":"http://127.0.0.1:8080/state","pointer":"/orders","expected_delta":1},{"name":"charges","url":"http://127.0.0.1:8080/state","pointer":"/charges","expected_delta":1}]}`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil || len(c.Checks) != 2 {
		t.Fatalf("load multiple checks: %+v, %v", c, err)
	}
}

func TestRetryResponseValidation(t *testing.T) {
	delta := int64(1)
	c := Config{
		Name: "response", Scenario: "lost-response",
		Request:       Request{Method: "POST", URL: "http://127.0.0.1:8080/write"},
		Observe:       Observation{URL: "http://127.0.0.1:8080/state", Pointer: "/count", ExpectedDelta: &delta},
		RetryResponse: &RetryResponse{AllowedStatuses: []int{200, 201}, SameJSONPointers: []string{"/order/id"}},
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	crash := c
	crash.Scenario = "crash-after-ack"
	crash.Service = &Service{Command: []string{"service"}, ReadyURL: "http://127.0.0.1:8080/health"}
	if err := crash.Validate(); err != nil {
		t.Fatalf("retry response should also work after restart: %v", err)
	}
	for _, test := range []struct {
		name string
		edit func(*Config)
		want string
	}{
		{"other scenario", func(c *Config) { c.Scenario = "concurrent-duplicates" }, "only applies"},
		{"bad status", func(c *Config) { c.RetryResponse.AllowedStatuses = []int{700} }, "HTTP codes"},
		{"duplicate status", func(c *Config) { c.RetryResponse.AllowedStatuses = []int{200, 200} }, "distinct"},
		{"bad pointer", func(c *Config) { c.RetryResponse.SameJSONPointers = []string{"bad"} }, "JSON pointer"},
		{"duplicate pointer", func(c *Config) { c.RetryResponse.SameJSONPointers = []string{"/id", "/id"} }, "duplicate"},
	} {
		t.Run(test.name, func(t *testing.T) {
			copy := c
			rule := *c.RetryResponse
			copy.RetryResponse = &rule
			test.edit(&copy)
			if err := copy.Validate(); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("got %v, want %q", err, test.want)
			}
		})
	}
}

func TestConcurrentResponseValidation(t *testing.T) {
	delta := int64(1)
	c := Config{
		Name: "statuses", Scenario: "concurrent-duplicates",
		Request:            Request{Method: "POST", URL: "http://127.0.0.1:8080/write"},
		Observe:            Observation{URL: "http://127.0.0.1:8080/state", Pointer: "/count", ExpectedDelta: &delta},
		ConcurrentResponse: &ConcurrentResponse{AllowedStatuses: []int{201, 409}},
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name     string
		statuses []int
		want     string
	}{
		{"empty", nil, "no_server_errors or 1 to 16"},
		{"bad code", []int{700}, "HTTP codes"},
		{"duplicate", []int{409, 409}, "distinct"},
	} {
		t.Run(test.name, func(t *testing.T) {
			copy := c
			copy.ConcurrentResponse = &ConcurrentResponse{AllowedStatuses: test.statuses}
			if err := copy.Validate(); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("got %v, want %q", err, test.want)
			}
		})
	}
	c.Scenario = "lost-response"
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "only applies") {
		t.Fatalf("wrong scenario: got %v", err)
	}
}

func TestKeyReuseValidationAndRunID(t *testing.T) {
	delta := int64(1)
	c := Config{
		Name: "changed-payload", Scenario: "key-reuse",
		Request:     Request{Method: "POST", URL: "http://127.0.0.1:8080/orders", Headers: map[string]string{"Idempotency-Key": "order-{{run_id}}"}, Body: json.RawMessage(`{"id":"{{run_id}}","amount":100}`)},
		ChangedBody: json.RawMessage(`{"amount":200,"id":"{{run_id}}"}`),
		Observe:     Observation{URL: "http://127.0.0.1:8080/state", Pointer: "/count", ExpectedDelta: &delta},
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if c.ReuseStatus() != 422 {
		t.Fatalf("default status = %d", c.ReuseStatus())
	}
	c.Resolve("fixed-id")
	if string(c.ChangedBody) != `{"amount":200,"id":"fixed-id"}` || c.Request.Headers["Idempotency-Key"] != "order-fixed-id" {
		t.Fatalf("run ID not resolved consistently: %+v", c)
	}
	c.ExpectedReuseStatus = 409
	if err := c.Validate(); err != nil {
		t.Fatalf("a declared 409 contract should be valid: %v", err)
	}
	c.ChangedBody = json.RawMessage(`{"amount":100,"id":"fixed-id"}`)
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "must change a JSON value") {
		t.Fatalf("key order alone is not a changed payload: %v", err)
	}
	c.ChangedBody = json.RawMessage(`{"amount":200,"id":"fixed-id"}`)
	c.Request.Headers = nil
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "Idempotency-Key") {
		t.Fatalf("missing key should fail validation: %v", err)
	}

	// Real APIs name the key differently, and some carry it in the body.
	for _, header := range []string{"X-Idempotency-Key", "PayPal-Request-Id", "Cko-Idempotency-Key", "idempotency-key"} {
		c.Request.Headers = map[string]string{header: "k"}
		if where, name := c.Request.Key(); where != "header" || name != header {
			t.Errorf("%s should count as a key header, got %q %q", header, where, name)
		}
		if err := c.Validate(); err != nil {
			t.Errorf("%s: %v", header, err)
		}
	}
	c.Request.Headers = map[string]string{"X-Request-Id": "trace"}
	if where, _ := c.Request.Key(); where != "" {
		t.Error("a tracing header is not an idempotency key")
	}
	c.Request.Body = json.RawMessage(`{"amount":100,"idempotency_key":"k1"}`)
	c.ChangedBody = json.RawMessage(`{"amount":200,"idempotency_key":"k2"}`)
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "keep the same idempotency_key") {
		t.Fatalf("a body key must be reused: %v", err)
	}
	c.ChangedBody = json.RawMessage(`{"amount":200,"idempotency_key":"k1"}`)
	if err := c.Validate(); err != nil {
		t.Fatalf("a key in the body should be enough: %v", err)
	}

	c.ReuseResponse = &ReuseResponse{AllowedStatuses: []int{400, 409, 422}}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("one way to declare reuse codes at a time: %v", err)
	}
	c.ExpectedReuseStatus = 0
	if err := c.Validate(); err != nil || len(c.ReuseStatuses()) != 3 {
		t.Fatalf("several reuse codes should be valid: %v", err)
	}
	c.ReuseResponse.AllowedStatuses = []int{200}
	if err := c.Validate(); err == nil {
		t.Fatal("a 2xx is not a rejection")
	}
}

func TestClientTimeoutValidation(t *testing.T) {
	delta := int64(1)
	c := Config{
		Name: "hang-up", Scenario: "client-timeout", HangUpAfter: "50ms",
		Request: Request{Method: "POST", URL: "http://127.0.0.1:8080/orders"},
		Observe: Observation{URL: "http://127.0.0.1:8080/state", Pointer: "/count", ExpectedDelta: &delta},
	}
	if err := c.Validate(); err != nil || c.HangUp().Milliseconds() != 50 {
		t.Fatalf("valid client-timeout rejected: %v", err)
	}
	c.RetryResponse = &RetryResponse{AllowedStatuses: []int{200, 409}}
	if err := c.Validate(); err != nil {
		t.Fatalf("allowed statuses should apply: %v", err)
	}
	c.RetryResponse.CompareIDs = true
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "never sees the first reply") {
		t.Fatalf("there is no first reply to compare: %v", err)
	}
	c.RetryResponse = nil
	for _, bad := range []string{"-1s", "11s", "soon"} {
		c.HangUpAfter = bad
		if err := c.Validate(); err == nil {
			t.Errorf("hang_up_after %q should be rejected", bad)
		}
	}
	c.HangUpAfter, c.Scenario = "50ms", "lost-response"
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "only applies to client-timeout") {
		t.Fatalf("hang_up_after belongs to one scenario: %v", err)
	}
}

// The published schema must know every setting the loader accepts, or
// editors would flag valid files.
func TestSchemaCoversEveryField(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "scenario.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var schema map[string]any
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	props := func(node map[string]any) map[string]any { return node["properties"].(map[string]any) }
	defs := schema["$defs"].(map[string]any)
	top := props(schema)
	for _, item := range []struct {
		where string
		value any
		known map[string]any
	}{
		{"scenario", Config{}, top},
		{"request", Request{}, props(top["request"].(map[string]any))},
		{"service", Service{}, props(top["service"].(map[string]any))},
		{"observe", Observation{}, props(defs["observation"].(map[string]any))},
		{"retry_response", RetryResponse{}, props(top["retry_response"].(map[string]any))},
		{"concurrent_response", ConcurrentResponse{}, props(top["concurrent_response"].(map[string]any))},
	} {
		typ := reflect.TypeOf(item.value)
		for i := 0; i < typ.NumField(); i++ {
			name := strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]
			if name == "" || name == "-" {
				continue
			}
			if _, ok := item.known[name]; !ok {
				t.Errorf("schema is missing %s.%s", item.where, name)
			}
		}
	}
}

func TestLoadAcceptsSchemaKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "schema.json")
	data := `{"$schema":"` + SchemaURL + `","scenario":"lost-response","request":{"method":"POST","url":"http://127.0.0.1:8080/write"},"observe":{"url":"http://127.0.0.1:8080/state","pointer":"/count","expected_delta":1}}`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Fatal(err)
	}
}

func TestHeadersReadSecretsFromTheEnvironment(t *testing.T) {
	t.Setenv("RECOVERYLAB_TEST_TOKEN", "s3cret")
	c := Config{
		Name:    "auth-{{env:RECOVERYLAB_TEST_TOKEN}}",
		Request: Request{URL: "http://127.0.0.1:8080/{{env:RECOVERYLAB_TEST_TOKEN}}", Headers: map[string]string{"Authorization": "Bearer {{env:RECOVERYLAB_TEST_TOKEN}}"}},
		Observe: Observation{Headers: map[string]string{"X-Key": "{{env:RECOVERYLAB_TEST_TOKEN}}-{{run_id}}"}},
	}
	if err := c.Resolve("r1"); err != nil {
		t.Fatal(err)
	}
	if c.Request.Headers["Authorization"] != "Bearer s3cret" || c.Observe.Headers["X-Key"] != "s3cret-r1" {
		t.Fatalf("headers not expanded: %+v", c)
	}
	if strings.Contains(c.Name, "s3cret") || strings.Contains(c.Request.URL, "s3cret") {
		t.Fatalf("a secret leaked outside the headers: %q %q", c.Name, c.Request.URL)
	}
	c.Request.Headers = map[string]string{"Authorization": "{{env:RECOVERYLAB_UNSET_A}} {{env:RECOVERYLAB_UNSET_A}}"}
	if err := c.Resolve("r2"); err == nil || !strings.Contains(err.Error(), "RECOVERYLAB_UNSET_A is not set") {
		t.Fatalf("missing variable: %v", err)
	}
}
