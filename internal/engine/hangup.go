package engine

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Wali05/recoverylab/internal/config"
)

// retryWaits is how long a client-timeout run backs off each time its retry
// is answered 409, which the IETF Idempotency-Key draft uses for "the first
// request is still running". Seven attempts spread over about three seconds.
var retryWaits = []time.Duration{50 * time.Millisecond, 100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond, 1600 * time.Millisecond}

// abandon sends the request, waits, and closes the connection without
// reading a reply: what the server sees when a client's own timeout fires, a
// phone loses signal, or a load balancer gives up on a slow request. Many
// frameworks cancel the handler at that point, so the work may be cut off
// partway through.
func abandon(ctx context.Context, req config.Request, wait time.Duration) error {
	target, err := url.Parse(req.URL)
	if err != nil {
		return err
	}
	var body io.Reader
	if len(req.Body) > 0 {
		body = bytes.NewReader(req.Body)
	}
	httpReq, err := http.NewRequestWithContext(ctx, strings.ToUpper(req.Method), req.URL, body)
	if err != nil {
		return err
	}
	for k, v := range req.Headers {
		httpReq.Header.Set(k, v)
	}
	address := target.Host
	if target.Port() == "" {
		port := "80"
		if target.Scheme == "https" {
			port = "443"
		}
		address = net.JoinHostPort(target.Hostname(), port)
	}
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return err
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	if target.Scheme == "https" {
		secure := tls.Client(conn, &tls.Config{ServerName: target.Hostname()})
		if err := secure.HandshakeContext(ctx); err != nil {
			return err
		}
		conn = secure
	}
	if err := httpReq.Write(conn); err != nil {
		return fmt.Errorf("write request: %w", err)
	}
	select {
	case <-time.After(wait):
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

func runClientTimeout(ctx context.Context, request config.Request, hangUp time.Duration, responseRule *config.RetryResponse, r *Report) error {
	if err := abandon(ctx, request, hangUp); err != nil {
		r.Attempts = append(r.Attempts, Attempt{Kind: "abandoned", ClientError: err.Error()})
		return fmt.Errorf("abandoned request: %w", err)
	}
	r.Attempts = append(r.Attempts, Attempt{Kind: "abandoned"})
	r.FaultInjected = true
	when := "as soon as it was sent"
	if hangUp > 0 {
		when = "after " + hangUp.String()
	}
	r.event("fault", "sent the operation and closed the connection "+when+", without reading a reply")

	// A contract that answers duplicates with 409 has nothing to wait for.
	conflictIsFinal := false
	if responseRule != nil {
		for _, status := range responseRule.AllowedStatuses {
			conflictIsFinal = conflictIsFinal || status == http.StatusConflict
		}
	}
	status, retries := 0, 0
	for {
		var err error
		status, err = send(ctx, request, request.URL)
		retries++
		kind := "retry"
		if retries > 1 {
			kind = fmt.Sprintf("retry-%d", retries)
		}
		r.Attempts = append(r.Attempts, Attempt{Kind: kind, HTTPStatus: status, ClientError: errorString(err)})
		if err != nil {
			return fmt.Errorf("retry request: %w", err)
		}
		if status != http.StatusConflict || conflictIsFinal || retries > len(retryWaits) {
			break
		}
		wait := retryWaits[retries-1]
		r.event("retry", fmt.Sprintf("HTTP 409, so the first request may still be running; trying again in %s", wait))
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return fmt.Errorf("retry request: %w", ctx.Err())
		}
	}
	r.event("retry", fmt.Sprintf("resent the same method, URL, body, and configured headers; HTTP %d", status))
	check, err := checkRetryResponse(responseRule, 0, nil, status, nil)
	if err != nil {
		return fmt.Errorf("check retry response: %w", err)
	}
	check.Retries = retries
	r.RetryResponse = &check
	if check.Passed {
		r.event("retry check", "retry response met the declared checks")
	} else {
		r.event("retry check", strings.Join(check.Issues, "; "))
	}
	return nil
}
