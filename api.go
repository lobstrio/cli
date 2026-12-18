package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	mrand "math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	defaultBase    = "https://api.lobstr.io"
	defaultTimeout = 180 * time.Second
	maxRetries     = 2
	maxRetryWait   = 60.0 // a longer retry_after (a day's quota) is said, not waited for
)

// APIError is an error as the API says it: {"error": {type, code, message, param, doc_url, ...}}.
type APIError struct {
	Status     int
	Type       string   `json:"type"`
	Code       string   `json:"code"`
	Message    string   `json:"message"`
	Param      string   `json:"param"`
	DocURL     string   `json:"doc_url"`
	RequestID  string   `json:"request_id"`
	Retryable  bool     `json:"retryable"`
	RetryAfter *float64 `json:"retry_after"`
}

func (e *APIError) Error() string { return e.Message }

// API talks to api.lobstr.io.
type API struct {
	app  *App
	base string
	key  string
}

// call is one request. `idempotent` says it is safe to send again after a lost connection: a GET, a DELETE, a run
// with its Idempotency-Key; never another POST.
type call struct {
	method     string
	path       string
	query      url.Values
	body       any
	auth       bool
	idemKey    string
	idempotent bool
	timeout    time.Duration
	accept     string
}

func (app *App) api() *API {
	base := strings.TrimRight(app.Env("LOBSTR_API_URL"), "/")
	if base == "" {
		base = defaultBase
	}
	return &API{app: app, base: base, key: app.apiKey()}
}

// userAgent names the command and its version first, as the SDKs do.
func userAgent() string {
	return fmt.Sprintf("lobstr-cli/%s %s/%s", version, runtime.GOOS, runtime.GOARCH)
}

// do sends a call, retried as the SDKs retry: a lost connection when the call is safe to send again, the error's
// own `retryable`, a 429 with `retry_after`, a 409 idempotency_in_flight, any 5xx.
func (a *API) do(c call) ([]byte, int, error) {
	var payload []byte
	if c.body != nil {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(c.body); err != nil {
			return nil, 0, err
		}
		payload = buf.Bytes()
	}
	for attempt := 0; ; attempt++ {
		body, status, err := a.once(c, payload)
		if err == nil {
			return body, status, nil
		}
		wait, again := retryWait(err, attempt, c.idempotent)
		if !again {
			return nil, status, err
		}
		a.app.Sleep(time.Duration(wait * float64(time.Second)))
	}
}

func (a *API) once(c call, payload []byte) ([]byte, int, error) {
	timeout := c.timeout
	if timeout == 0 {
		timeout = defaultTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	target := a.base + c.path
	if len(c.query) > 0 {
		target += "?" + c.query.Encode()
	}
	var reader io.Reader
	if payload != nil {
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, c.method, target, reader)
	if err != nil {
		return nil, 0, err
	}
	accept := c.accept
	if accept == "" {
		accept = "application/json"
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", userAgent())
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.auth {
		if a.key == "" {
			return nil, 0, &APIError{Status: 401, Code: "missing_api_key", Message: "You are not signed in."}
		}
		req.Header.Set("Authorization", "Bearer "+a.key)
	}
	if c.idemKey != "" {
		req.Header.Set("Idempotency-Key", c.idemKey)
	}
	res, err := a.app.HTTP.Do(req)
	if err != nil {
		return nil, 0, &connError{host: req.URL.Host, timeout: errors.Is(err, context.DeadlineExceeded), cause: err}
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, res.StatusCode, &connError{host: req.URL.Host, cause: err}
	}
	if res.StatusCode >= 400 {
		return nil, res.StatusCode, apiError(res, body)
	}
	return body, res.StatusCode, nil
}

// connError is no answer at all: the network, or the client's own timeout.
type connError struct {
	host    string
	timeout bool
	cause   error
}

func (e *connError) Error() string {
	if e.timeout {
		return fmt.Sprintf("No answer from %s in time.", e.host)
	}
	return fmt.Sprintf("Could not reach %s: %v", e.host, rootCause(e.cause))
}

func rootCause(err error) error {
	for {
		next := errors.Unwrap(err)
		if next == nil {
			return err
		}
		err = next
	}
}

func apiError(res *http.Response, body []byte) *APIError {
	var envelope struct {
		Error json.RawMessage `json:"error"`
	}
	out := &APIError{Status: res.StatusCode}
	if json.Unmarshal(body, &envelope) == nil && len(envelope.Error) > 0 {
		if json.Unmarshal(envelope.Error, out) != nil {
			// {"error": "text"}: an older shape, or a proxy's.
			var text string
			if json.Unmarshal(envelope.Error, &text) == nil {
				out.Message = text
			}
		}
	}
	out.Status = res.StatusCode
	if out.Message == "" {
		out.Message = fmt.Sprintf("The API answered %d.", res.StatusCode)
	}
	if out.Code == "" {
		out.Code = fmt.Sprintf("http_%d", res.StatusCode)
	}
	if out.RequestID == "" {
		out.RequestID = res.Header.Get("X-Request-Id")
	}
	if out.RetryAfter == nil {
		if after := res.Header.Get("Retry-After"); after != "" {
			var seconds float64
			if _, err := fmt.Sscanf(after, "%g", &seconds); err == nil {
				out.RetryAfter = &seconds
			}
		}
	}
	return out
}

// retryWait says how long to wait before sending a call again, or that it is not sent again.
func retryWait(err error, attempt int, idempotent bool) (float64, bool) {
	if attempt >= maxRetries {
		return 0, false
	}
	backoff := math.Min(8, 0.5*math.Pow(2, float64(attempt))) * (0.5 + mrand.Float64()/2)
	var lost *connError
	if errors.As(err, &lost) {
		return backoff, idempotent
	}
	var api *APIError
	if !errors.As(err, &api) {
		return 0, false
	}
	inFlight := api.Code == "idempotency_in_flight"
	if !(api.Retryable || inFlight || (api.Status == 429 && api.RetryAfter != nil) || api.Status >= 500) {
		return 0, false
	}
	if !idempotent && api.Status >= 500 && !api.Retryable {
		return 0, false // a POST the service may have started: its error is said, the person decides
	}
	wait := backoff
	if api.RetryAfter != nil {
		wait = *api.RetryAfter
	} else if inFlight {
		wait = 2
	}
	if wait > maxRetryWait {
		return 0, false
	}
	return wait, true
}

func (a *API) get(path string, query url.Values, auth bool) ([]byte, error) {
	body, _, err := a.do(call{method: "GET", path: path, query: query, auth: auth, idempotent: true})
	return body, err
}

// newKey makes a UUID4, for an Idempotency-Key.
func newKey() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// --- credentials ----------------------------------------------------------------------------------------------------

// credentials is what `lobstr login` keeps: the account's API key and the email it was given for. One file,
// readable by its owner only.
type credentials struct {
	APIKey string `json:"api_key"`
	Email  string `json:"email,omitempty"`
}

func (app *App) credentialsPath() string { return filepath.Join(app.lobstrDir(), "credentials.json") }

func (app *App) readCredentials() credentials {
	var c credentials
	if raw, err := os.ReadFile(app.credentialsPath()); err == nil {
		_ = json.Unmarshal(raw, &c)
	}
	return c
}

func (app *App) writeCredentials(c credentials) error {
	if err := os.MkdirAll(app.lobstrDir(), 0o700); err != nil {
		return err
	}
	raw, _ := json.MarshalIndent(c, "", "  ")
	tmp := app.credentialsPath() + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, app.credentialsPath())
}

// apiKey is LOBSTR_API_KEY when set, else the key `lobstr login` kept.
func (app *App) apiKey() string {
	if key := strings.TrimSpace(app.Env("LOBSTR_API_KEY")); key != "" {
		return key
	}
	return app.readCredentials().APIKey
}
