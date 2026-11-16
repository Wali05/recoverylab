package config

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Wali05/recoverylab/internal/strictjson"
)

// SchemaURL lets editors autocomplete and check scenario files.
const SchemaURL = "https://raw.githubusercontent.com/Wali05/recoverylab/main/docs/scenario.schema.json"

// Config describes one reproducible failure experiment.
type Config struct {
	Schema              string              `json:"$schema,omitempty"`
	Name                string              `json:"name"`
	Scenario            string              `json:"scenario"`
	Timeout             string              `json:"timeout,omitempty"`
	Concurrency         int                 `json:"concurrency,omitempty"`
	Service             *Service            `json:"service,omitempty"`
	Request             Request             `json:"request"`
	ChangedBody         json.RawMessage     `json:"changed_body,omitempty"`
	ExpectedReuseStatus int                 `json:"expected_reuse_status,omitempty"`
	Observe             Observation         `json:"observe,omitempty"`
	Checks              []Observation       `json:"checks,omitempty"`
	ReuseResponse       *ReuseResponse      `json:"reuse_response,omitempty"`
	HangUpAfter         string              `json:"hang_up_after,omitempty"`
	RetryResponse       *RetryResponse      `json:"retry_response,omitempty"`
	ConcurrentResponse  *ConcurrentResponse `json:"concurrent_response,omitempty"`
	SourceDir           string              `json:"-"`
}

// The failures RecoveryLab can inject, in the order an audit runs them.
const (
	LostResponse         = "lost-response"
	ClientTimeout        = "client-timeout"
	ConcurrentDuplicates = "concurrent-duplicates"
	KeyReuse             = "key-reuse"
	CrashAfterAck        = "crash-after-ack"
)

// ReuseResponse lists the 4xx codes that count as rejecting a reused key.
// APIs disagree here: the IETF draft says 422, and published APIs also use
// 400 and 409. Use it instead of expected_reuse_status to accept several.
type ReuseResponse struct {
	AllowedStatuses []int `json:"allowed_statuses,omitempty"`
}

// RetryResponse adds checks for a retry after a lost response or process restart.
// Lost-response retries require 2xx by default, even when this field is omitted.
type RetryResponse struct {
	AllowedStatuses  []int    `json:"allowed_statuses,omitempty"`
	SameJSONPointers []string `json:"same_json_pointers,omitempty"`
	// CompareIDs finds ID fields such as /id or /order_id in the original
	// reply and requires a 2xx retry to return the same values. It is used
	// only when SameJSONPointers is empty.
	CompareIDs bool `json:"compare_ids,omitempty"`
}

// ConcurrentResponse checks the HTTP codes returned by an overlapping burst.
// In-progress conflicts such as 409 may be listed when the API promises them.
type ConcurrentResponse struct {
	AllowedStatuses []int `json:"allowed_statuses,omitempty"`
	// NoServerErrors fails a burst in which any copy gets a 5xx. A duplicate
	// that arrives while the first request is running should get a 409.
	NoServerErrors bool `json:"no_server_errors,omitempty"`
}

type Service struct {
	Command        []string `json:"command"`
	WorkingDir     string   `json:"working_dir,omitempty"`
	ReadyURL       string   `json:"ready_url"`
	StartupTimeout string   `json:"startup_timeout,omitempty"`
}

type Request struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    json.RawMessage   `json:"body,omitempty"`
}

type Observation struct {
	Name          string            `json:"name,omitempty"`
	URL           string            `json:"url"`
	Headers       map[string]string `json:"headers,omitempty"`
	Pointer       string            `json:"pointer"`
	Measure       string            `json:"measure,omitempty"`
	ExpectedDelta *int64            `json:"expected_delta"`
}

// Many list endpoints return an array instead of a count. "length" counts the
// items in the array at Pointer so no shim service is needed.
const (
	MeasureValue  = "value"
	MeasureLength = "length"
)

func (o Observation) Counts() string {
	if o.Measure == "" {
		return MeasureValue
	}
	return o.Measure
}

func Load(path string) (Config, error) {
	c, err := Parse(path)
	if err != nil {
		return Config{}, err
	}
	return c, c.Validate()
}

// Parse reads a scenario strictly but leaves validation to the caller. An
// audit uses this because it fills in the scenario itself.
func Parse(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	if err := strictjson.RejectDuplicateKeys(data); err != nil {
		return Config{}, fmt.Errorf("parse %s: %w", path, err)
	}
	var c Config
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return Config{}, errors.New("scenario file must contain exactly one JSON object")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return Config{}, err
	}
	c.SourceDir = filepath.Dir(abs)
	if c.Name == "" {
		c.Name = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
	return c, nil
}

func NewRunID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// Resolve fills in {{run_id}} everywhere and {{env:NAME}} in header values.
// Environment values are read only into headers, so a token never ends up in
// a report, which shows names and URLs but never headers.
func (c *Config) Resolve(runID string) error {
	replace := func(s string) string { return strings.ReplaceAll(s, "{{run_id}}", runID) }
	var missing []string
	headers := func(in map[string]string) map[string]string {
		out := make(map[string]string, len(in))
		for k, v := range in {
			value, unset := expandEnv(replace(v))
			missing = append(missing, unset...)
			out[k] = value
		}
		return out
	}
	c.Name = replace(c.Name)
	c.Request.URL = replace(c.Request.URL)
	c.Request.Headers = headers(c.Request.Headers)
	c.Request.Body = json.RawMessage(replace(string(c.Request.Body)))
	c.ChangedBody = json.RawMessage(replace(string(c.ChangedBody)))
	c.Observe.Name = replace(c.Observe.Name)
	c.Observe.URL = replace(c.Observe.URL)
	c.Observe.Headers = headers(c.Observe.Headers)
	checks := make([]Observation, len(c.Checks))
	copy(checks, c.Checks)
	for i := range checks {
		checks[i].Name = replace(checks[i].Name)
		checks[i].URL = replace(checks[i].URL)
		checks[i].Headers = headers(checks[i].Headers)
	}
	c.Checks = checks
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("environment variable %s is not set; the scenario's headers use it", strings.Join(slices.Compact(missing), ", "))
	}
	return nil
}

var envRef = regexp.MustCompile(`\{\{env:([A-Za-z_][A-Za-z0-9_]*)\}\}`)

func expandEnv(s string) (string, []string) {
	var missing []string
	out := envRef.ReplaceAllStringFunc(s, func(ref string) string {
		name := envRef.FindStringSubmatch(ref)[1]
		value, ok := os.LookupEnv(name)
		if !ok {
			missing = append(missing, name)
		}
		return value
	})
	return out, missing
}

func (c Config) Observations() []Observation {
	if len(c.Checks) > 0 {
		return c.Checks
	}
	return []Observation{c.Observe}
}

func (c Config) Duration() time.Duration {
	if c.Timeout == "" {
		return 20 * time.Second
	}
	d, _ := time.ParseDuration(c.Timeout)
	return d
}

func (c Config) Workers() int {
	if c.Concurrency == 0 {
		return 16
	}
	return c.Concurrency
}

func (c Config) ReuseStatus() int {
	if c.ExpectedReuseStatus == 0 {
		return 422
	}
	return c.ExpectedReuseStatus
}

// ReuseStatuses lists every code that counts as rejecting a reused key.
func (c Config) ReuseStatuses() []int {
	if c.ReuseResponse != nil && len(c.ReuseResponse.AllowedStatuses) > 0 {
		return c.ReuseResponse.AllowedStatuses
	}
	return []int{c.ReuseStatus()}
}

// HangUp is how long a client-timeout run waits after sending the request
// before it closes the connection. Zero hangs up as soon as the request is
// on the wire, while the handler is still working.
func (c Config) HangUp() time.Duration {
	if c.HangUpAfter == "" {
		return 0
	}
	d, _ := time.ParseDuration(c.HangUpAfter)
	return d
}

// KeyHeaders are the names published APIs use for an idempotency key that
// don't contain the word "idempotency". Any header whose name does contain it
// (Idempotency-Key, X-Idempotency-Key, Cko-Idempotency-Key, ...) also counts.
var KeyHeaders = []string{"PayPal-Request-Id"}

// IsKeyName reports whether a header or body field name carries an
// idempotency key.
func IsKeyName(name string) bool {
	if strings.Contains(strings.ToLower(name), "idempotency") {
		return true
	}
	for _, known := range KeyHeaders {
		if strings.EqualFold(name, known) {
			return true
		}
	}
	return false
}

// Key finds the idempotency key a request carries: a header such as
// Idempotency-Key, or failing that a top-level body field such as
// idempotency_key. It returns where the key is ("header" or "body") and its
// name, or empty strings when the request has none.
func (r Request) Key() (where, name string) {
	names := make([]string, 0, len(r.Headers))
	for k, v := range r.Headers {
		if IsKeyName(k) && strings.TrimSpace(v) != "" {
			names = append(names, k)
		}
	}
	if len(names) > 0 {
		sort.Strings(names)
		return "header", names[0]
	}
	for k, v := range bodyFields(r.Body) {
		if text, ok := v.(string); ok && IsKeyName(k) && strings.TrimSpace(text) != "" {
			names = append(names, k)
		}
	}
	if len(names) > 0 {
		sort.Strings(names)
		return "body", names[0]
	}
	return "", ""
}

func bodyFields(body json.RawMessage) map[string]any {
	var fields map[string]any
	if len(body) == 0 || json.Unmarshal(body, &fields) != nil {
		return nil
	}
	return fields
}

func (s Service) StartupDuration() time.Duration {
	if s.StartupTimeout == "" {
		return 10 * time.Second
	}
	d, _ := time.ParseDuration(s.StartupTimeout)
	return d
}

func (c Config) Validate() error {
	if c.Name == "" {
		return errors.New("name is required")
	}
	switch c.Scenario {
	case LostResponse, ClientTimeout, ConcurrentDuplicates, KeyReuse, CrashAfterAck:
	default:
		return errors.New("scenario must be lost-response, client-timeout, concurrent-duplicates, key-reuse, or crash-after-ack")
	}
	if c.HangUpAfter != "" {
		if c.Scenario != ClientTimeout {
			return errors.New("hang_up_after only applies to client-timeout")
		}
		d, err := time.ParseDuration(c.HangUpAfter)
		if err != nil || d < 0 || d > 10*time.Second {
			return errors.New("hang_up_after must be a duration from 0s to 10s, such as 50ms")
		}
	}
	if c.Scenario == ConcurrentDuplicates {
		if c.Workers() < 2 || c.Workers() > 64 {
			return errors.New("concurrency must be between 2 and 64")
		}
	} else if c.Concurrency != 0 {
		return errors.New("concurrency only applies to concurrent-duplicates")
	}
	if c.RetryResponse != nil {
		if c.Scenario != LostResponse && c.Scenario != CrashAfterAck && c.Scenario != ClientTimeout {
			return errors.New("retry_response only applies to lost-response, client-timeout, or crash-after-ack")
		}
		if c.Scenario == ClientTimeout && (len(c.RetryResponse.SameJSONPointers) > 0 || c.RetryResponse.CompareIDs) {
			return errors.New("client-timeout never sees the first reply, so retry_response can only set allowed_statuses")
		}
		if len(c.RetryResponse.AllowedStatuses) > 16 {
			return errors.New("retry_response.allowed_statuses may contain at most 16 codes")
		}
		seenStatuses := map[int]bool{}
		for _, status := range c.RetryResponse.AllowedStatuses {
			if status < 200 || status > 599 || seenStatuses[status] {
				return errors.New("retry_response.allowed_statuses must contain distinct HTTP codes from 200 to 599")
			}
			seenStatuses[status] = true
		}
		if len(c.RetryResponse.SameJSONPointers) > 16 {
			return errors.New("retry_response.same_json_pointers may contain at most 16 pointers")
		}
		seenPointers := map[string]bool{}
		for _, pointer := range c.RetryResponse.SameJSONPointers {
			if !ValidJSONPointer(pointer) || seenPointers[pointer] {
				return fmt.Errorf("retry_response.same_json_pointers contains an invalid or duplicate JSON pointer %q", pointer)
			}
			seenPointers[pointer] = true
		}
	}
	if c.ConcurrentResponse != nil {
		if c.Scenario != ConcurrentDuplicates {
			return errors.New("concurrent_response only applies to concurrent-duplicates")
		}
		if (len(c.ConcurrentResponse.AllowedStatuses) == 0 && !c.ConcurrentResponse.NoServerErrors) || len(c.ConcurrentResponse.AllowedStatuses) > 16 {
			return errors.New("concurrent_response needs no_server_errors or 1 to 16 allowed_statuses")
		}
		seenStatuses := map[int]bool{}
		for _, status := range c.ConcurrentResponse.AllowedStatuses {
			if status < 200 || status > 599 || seenStatuses[status] {
				return errors.New("concurrent_response.allowed_statuses must contain distinct HTTP codes from 200 to 599")
			}
			seenStatuses[status] = true
		}
	}
	if c.Timeout != "" {
		d, err := time.ParseDuration(c.Timeout)
		if err != nil || d <= 0 {
			return errors.New("timeout must be a positive duration, such as 20s")
		}
	}
	if c.Request.Method == "" {
		return errors.New("request.method is required")
	}
	switch strings.ToUpper(c.Request.Method) {
	case "POST", "PUT", "PATCH", "DELETE":
	default:
		return errors.New("request.method must be POST, PUT, PATCH, or DELETE")
	}
	if err := localHTTPURL(c.Request.URL); err != nil {
		return fmt.Errorf("request.url: %w", err)
	}
	hasObserve := c.Observe.Name != "" || c.Observe.URL != "" || c.Observe.ExpectedDelta != nil || c.Observe.Pointer != "" || c.Observe.Measure != "" || len(c.Observe.Headers) != 0
	if len(c.Checks) > 0 && hasObserve {
		return errors.New("use either observe or checks, not both")
	}
	if len(c.Checks) > 16 {
		return errors.New("checks may contain at most 16 observations")
	}
	names := map[string]bool{}
	for i, o := range c.Observations() {
		label := "observe"
		if len(c.Checks) > 0 {
			label = fmt.Sprintf("checks[%d]", i)
			if o.Name == "" {
				return fmt.Errorf("%s.name is required", label)
			}
			if names[o.Name] {
				return fmt.Errorf("duplicate check name %q", o.Name)
			}
			names[o.Name] = true
		}
		if err := localHTTPURL(o.URL); err != nil {
			return fmt.Errorf("%s.url: %w", label, err)
		}
		if o.ExpectedDelta == nil {
			return fmt.Errorf("%s.expected_delta is required", label)
		}
		if !ValidJSONPointer(o.Pointer) {
			return fmt.Errorf("%s.pointer must be an RFC 6901 JSON pointer, such as /count", label)
		}
		if o.Measure != "" && o.Measure != MeasureValue && o.Measure != MeasureLength {
			return fmt.Errorf("%s.measure must be value or length", label)
		}
		for k, v := range o.Headers {
			if strings.ContainsAny(k, "\r\n") || strings.ContainsAny(v, "\r\n") {
				return fmt.Errorf("%s.headers cannot contain line breaks", label)
			}
		}
	}
	if len(c.Request.Body) > 0 && !json.Valid(c.Request.Body) {
		return errors.New("request.body must be valid JSON")
	}
	if len(c.Request.Body) > 1<<20 {
		return errors.New("request.body must be at most 1 MiB")
	}
	if c.Scenario == KeyReuse {
		if len(c.Request.Body) == 0 || len(c.ChangedBody) == 0 || !json.Valid(c.ChangedBody) {
			return errors.New("key-reuse requires valid request.body and changed_body JSON")
		}
		if len(c.ChangedBody) > 1<<20 {
			return errors.New("changed_body must be at most 1 MiB")
		}
		var original, changed any
		originalDecoder := json.NewDecoder(bytes.NewReader(c.Request.Body))
		originalDecoder.UseNumber()
		changedDecoder := json.NewDecoder(bytes.NewReader(c.ChangedBody))
		changedDecoder.UseNumber()
		if err := originalDecoder.Decode(&original); err != nil {
			return fmt.Errorf("request.body: %w", err)
		}
		if err := changedDecoder.Decode(&changed); err != nil {
			return fmt.Errorf("changed_body: %w", err)
		}
		if reflect.DeepEqual(original, changed) {
			return errors.New("changed_body must change a JSON value, not just formatting or key order")
		}
		if c.ReuseStatus() < 400 || c.ReuseStatus() > 499 {
			return errors.New("expected_reuse_status must be a 4xx HTTP status")
		}
		if c.ReuseResponse != nil {
			if c.ExpectedReuseStatus != 0 {
				return errors.New("use either expected_reuse_status or reuse_response, not both")
			}
			if len(c.ReuseResponse.AllowedStatuses) == 0 || len(c.ReuseResponse.AllowedStatuses) > 16 {
				return errors.New("reuse_response.allowed_statuses needs 1 to 16 codes")
			}
			seenStatuses := map[int]bool{}
			for _, status := range c.ReuseResponse.AllowedStatuses {
				if status < 400 || status > 499 || seenStatuses[status] {
					return errors.New("reuse_response.allowed_statuses must contain distinct 4xx HTTP codes")
				}
				seenStatuses[status] = true
			}
		}
		where, name := c.Request.Key()
		if where == "" {
			return errors.New("key-reuse requires an idempotency key: a header such as Idempotency-Key, or a body field such as idempotency_key")
		}
		if where == "body" && !reflect.DeepEqual(bodyFields(c.Request.Body)[name], bodyFields(c.ChangedBody)[name]) {
			return fmt.Errorf("changed_body must keep the same %s, so the key is reused", name)
		}
	} else if len(c.ChangedBody) > 0 || c.ExpectedReuseStatus != 0 || c.ReuseResponse != nil {
		return errors.New("changed_body, expected_reuse_status, and reuse_response only apply to key-reuse")
	}
	for k, v := range c.Request.Headers {
		if strings.ContainsAny(k, "\r\n") || strings.ContainsAny(v, "\r\n") {
			return errors.New("request.headers cannot contain line breaks")
		}
	}
	if c.Scenario == CrashAfterAck && c.Service == nil {
		return errors.New("crash-after-ack requires a managed service")
	}
	if c.Service != nil {
		if len(c.Service.Command) == 0 || c.Service.Command[0] == "" {
			return errors.New("service.command requires an executable and optional arguments")
		}
		if err := localHTTPURL(c.Service.ReadyURL); err != nil {
			return fmt.Errorf("service.ready_url: %w", err)
		}
		if c.Service.StartupTimeout != "" {
			d, err := time.ParseDuration(c.Service.StartupTimeout)
			if err != nil || d <= 0 {
				return errors.New("service.startup_timeout must be a positive duration")
			}
		}
	}
	return nil
}

// ValidJSONPointer checks the RFC 6901 string syntax. Resolution against a
// particular JSON document is checked separately by the observer.
func ValidJSONPointer(pointer string) bool {
	if pointer == "" {
		return true
	}
	if !strings.HasPrefix(pointer, "/") {
		return false
	}
	for i := 0; i < len(pointer); i++ {
		if pointer[i] != '~' {
			continue
		}
		i++
		if i == len(pointer) || (pointer[i] != '0' && pointer[i] != '1') {
			return false
		}
	}
	return true
}

// LocalURL reports whether raw is an HTTP URL on this machine, the only
// kind of target RecoveryLab talks to.
func LocalURL(raw string) error { return localHTTPURL(raw) }

func localHTTPURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u == nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("must be an absolute HTTP URL")
	}
	host := u.Hostname()
	if !strings.EqualFold(host, "localhost") && (net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback()) {
		return errors.New("only loopback targets are supported (localhost, 127.0.0.1, or ::1)")
	}
	return nil
}
