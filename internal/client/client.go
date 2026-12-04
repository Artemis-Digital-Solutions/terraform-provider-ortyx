// Package client is a small hand-written client for the Ortyx organisation API.
//
// It authenticates as an organisation API client (Keycloak client credentials), caches the token until 30 seconds
// before it expires, refreshes it once on a 401, retries throttled and failed requests, and never logs secrets.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// Config is what the provider block (or ORTYX_* environment variables) supplies.
type Config struct {
	Endpoint       string
	OrganisationID int64
	TokenURL       string
	ClientID       string
	ClientSecret   string
	UserAgent      string
	HTTPClient     *http.Client
	// RetryBase is the first back-off delay for 5xx retries (doubles each time). Defaults to one second.
	RetryBase time.Duration
	// MaxRetryAfter caps how long a Retry-After header can make a request wait. Defaults to one minute.
	MaxRetryAfter time.Duration
}

// Client talks to one organisation.
type Client struct {
	cfg  Config
	http *http.Client

	mu      sync.Mutex
	token   string
	expires time.Time
}

// APIError is a non-2xx answer from Ortyx; Detail is the ProblemDetail message Ortyx sends.
type APIError struct {
	Method string
	Path   string
	Status int
	Detail string
	// Body is the raw answer, for errors that carry more than a message (see FlowValidationError).
	Body []byte
}

func (e *APIError) Error() string {
	if e.Detail != "" {
		return fmt.Sprintf("Ortyx answered %d to %s %s: %s", e.Status, e.Method, e.Path, e.Detail)
	}
	return fmt.Sprintf("Ortyx answered %d to %s %s", e.Status, e.Method, e.Path)
}

// IsNotFound reports whether err is a 404 from Ortyx.
func IsNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound
}

// New checks the configuration and returns a client. It doesn't call Ortyx.
func New(cfg Config) (*Client, error) {
	var missing []string
	if cfg.Endpoint == "" {
		missing = append(missing, "endpoint (ORTYX_ENDPOINT)")
	}
	if cfg.OrganisationID < 1 {
		missing = append(missing, "organisation_id (ORTYX_ORGANISATION_ID)")
	}
	if cfg.TokenURL == "" {
		missing = append(missing, "token_url (ORTYX_TOKEN_URL)")
	}
	if cfg.ClientID == "" {
		missing = append(missing, "client_id (ORTYX_CLIENT_ID)")
	}
	if cfg.ClientSecret == "" {
		missing = append(missing, "client_secret (ORTYX_CLIENT_SECRET)")
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("the Ortyx provider needs %s", strings.Join(missing, ", "))
	}
	cfg.Endpoint = strings.TrimRight(cfg.Endpoint, "/")
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 60 * time.Second}
	}
	if cfg.RetryBase == 0 {
		cfg.RetryBase = time.Second
	}
	if cfg.MaxRetryAfter == 0 {
		cfg.MaxRetryAfter = time.Minute
	}
	if cfg.UserAgent == "" {
		cfg.UserAgent = "terraform-provider-ortyx"
	}
	return &Client{cfg: cfg, http: cfg.HTTPClient}, nil
}

// OrganisationID is the organisation every call is scoped to.
func (c *Client) OrganisationID() int64 { return c.cfg.OrganisationID }

// ---- Token ------------------------------------------------------------------------------------------------------

func (c *Client) accessToken(ctx context.Context, refresh bool) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !refresh && c.token != "" && time.Now().Before(c.expires) {
		return c.token, nil
	}
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {c.cfg.ClientID}, "client_secret": {c.cfg.ClientSecret}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.cfg.UserAgent)
	tflog.Debug(ctx, "Ortyx: requesting an access token", map[string]any{"token_url": c.cfg.TokenURL, "client_id": c.cfg.ClientID})
	res, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("requesting an Ortyx access token: %w", err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK {
		// The token endpoint's error body never contains the secret, but keep it short and redacted anyway.
		return "", fmt.Errorf("the token endpoint answered %d: %s", res.StatusCode, truncate(Redact(body), 300))
	}
	var token struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &token); err != nil || token.AccessToken == "" {
		return "", errors.New("the token endpoint didn't return an access_token")
	}
	lifetime := time.Duration(token.ExpiresIn)*time.Second - 30*time.Second
	if lifetime < 0 {
		lifetime = 0
	}
	c.token, c.expires = token.AccessToken, time.Now().Add(lifetime)
	return c.token, nil
}

// ---- Requests ---------------------------------------------------------------------------------------------------

// Do sends a request to /organisations/{organisation}{path}. body is JSON-encoded when not nil; out, when not nil,
// receives the JSON answer. It returns the status code (useful to tell 200 from 201).
func (c *Client) Do(ctx context.Context, method, path string, query url.Values, body, out any) (int, error) {
	return c.do(ctx, method, fmt.Sprintf("/organisations/%d%s", c.cfg.OrganisationID, path), query, body, out)
}

// DoRaw is Do without the organisation prefix (for /organisations/{id} itself).
func (c *Client) DoRaw(ctx context.Context, method, path string, query url.Values, body, out any) (int, error) {
	return c.do(ctx, method, path, query, body, out)
}

func (c *Client) do(ctx context.Context, method, path string, query url.Values, body, out any) (int, error) {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return 0, err
		}
	}
	target := c.cfg.Endpoint + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	refreshed := false
	serverRetries := 0
	for {
		token, err := c.accessToken(ctx, false)
		if err != nil {
			return 0, err
		}
		req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(payload))
		if err != nil {
			return 0, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", c.cfg.UserAgent)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		fields := map[string]any{"method": method, "path": path}
		if payload != nil {
			fields["body"] = Redact(payload)
		}
		tflog.Debug(ctx, "Ortyx request", fields)

		res, err := c.http.Do(req)
		if err != nil {
			if serverRetries < 3 && idempotent(method) && ctx.Err() == nil {
				if waitErr := sleep(ctx, c.cfg.RetryBase<<serverRetries); waitErr != nil {
					return 0, waitErr
				}
				serverRetries++
				continue
			}
			return 0, fmt.Errorf("%s %s: %w", method, path, err)
		}
		data, readErr := io.ReadAll(io.LimitReader(res.Body, 16<<20))
		res.Body.Close()
		if readErr != nil {
			return res.StatusCode, readErr
		}
		tflog.Debug(ctx, "Ortyx response", map[string]any{"method": method, "path": path, "status": res.StatusCode, "body": truncate(Redact(data), 4000)})

		switch {
		case res.StatusCode == http.StatusUnauthorized && !refreshed:
			// The token may have been revoked or the clock skewed: fetch a new one, once.
			refreshed = true
			if _, err := c.accessToken(ctx, true); err != nil {
				return res.StatusCode, err
			}
			continue
		case res.StatusCode == http.StatusTooManyRequests || res.StatusCode == http.StatusServiceUnavailable:
			// Rejected before any work was done, so safe to repeat for every method.
			if serverRetries < 5 {
				wait := retryAfter(res.Header.Get("Retry-After"), c.cfg.RetryBase<<serverRetries, c.cfg.MaxRetryAfter)
				tflog.Info(ctx, "Ortyx is busy; retrying", map[string]any{"status": res.StatusCode, "wait": wait.String()})
				if err := sleep(ctx, wait); err != nil {
					return res.StatusCode, err
				}
				serverRetries++
				continue
			}
		case res.StatusCode >= 500 && idempotent(method) && serverRetries < 3:
			// A POST may have been applied before the error, so only idempotent requests are repeated.
			if err := sleep(ctx, c.cfg.RetryBase<<serverRetries); err != nil {
				return res.StatusCode, err
			}
			serverRetries++
			continue
		}

		if res.StatusCode < 200 || res.StatusCode > 299 {
			return res.StatusCode, &APIError{Method: method, Path: path, Status: res.StatusCode, Detail: problemDetail(data), Body: data}
		}
		if out != nil && len(bytes.TrimSpace(data)) > 0 {
			if err := json.Unmarshal(data, out); err != nil {
				return res.StatusCode, fmt.Errorf("reading Ortyx's answer to %s %s: %w", method, path, err)
			}
		}
		return res.StatusCode, nil
	}
}

func idempotent(method string) bool {
	return method == http.MethodGet || method == http.MethodPut || method == http.MethodDelete || method == http.MethodHead
}

func sleep(ctx context.Context, wait time.Duration) error {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// retryAfter reads a Retry-After header (seconds or an HTTP date), falling back to the given delay.
func retryAfter(header string, fallback, max time.Duration) time.Duration {
	wait := fallback
	if header != "" {
		if seconds, err := strconv.Atoi(strings.TrimSpace(header)); err == nil && seconds >= 0 {
			wait = time.Duration(seconds) * time.Second
		} else if at, err := http.ParseTime(header); err == nil {
			wait = time.Until(at)
		}
	}
	if wait < 0 {
		wait = 0
	}
	if wait > max {
		wait = max
	}
	return wait
}

// problemDetail picks the message out of a Spring ProblemDetail (or any JSON error body).
func problemDetail(data []byte) string {
	var problem struct {
		Detail  string `json:"detail"`
		Title   string `json:"title"`
		Message string `json:"message"`
		Errors  []struct {
			Field   string `json:"field"`
			Path    string `json:"path"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if json.Unmarshal(data, &problem) != nil {
		return truncate(strings.TrimSpace(string(data)), 300)
	}
	message := problem.Detail
	if message == "" {
		message = problem.Message
	}
	if message == "" {
		message = problem.Title
	}
	for _, issue := range problem.Errors {
		where := issue.Path
		if where == "" {
			where = issue.Field
		}
		message += fmt.Sprintf("; %s: %s", where, issue.Message)
	}
	return message
}

func truncate(text string, max int) string {
	if len(text) <= max {
		return text
	}
	return text[:max] + "…"
}

// ---- Redaction --------------------------------------------------------------------------------------------------

var secretKeys = map[string]bool{
	"secret": true, "clientsecret": true, "client_secret": true, "access_token": true, "refresh_token": true,
	"password": true, "token": true, "authorization": true,
}

// Redact returns a JSON body with secret values replaced by "***". Non-JSON bodies are returned as they are.
func Redact(data []byte) string {
	var value any
	if json.Unmarshal(data, &value) != nil {
		return string(data)
	}
	redacted, err := json.Marshal(redactValue(value))
	if err != nil {
		return "(unprintable)"
	}
	return string(redacted)
}

func redactValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			if secretKeys[strings.ToLower(key)] {
				if child != nil && child != "" {
					typed[key] = "***"
				}
				continue
			}
			typed[key] = redactValue(child)
		}
	case []any:
		for i, child := range typed {
			typed[i] = redactValue(child)
		}
	}
	return value
}
