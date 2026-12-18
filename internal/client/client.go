// Package client is a small typed client for the NCHC IIC VPS and VRM
// (image registry) APIs. The upstream API documentation is at
// https://docs.central.iic.nchc.org.tw/.
//
// All request paths in this package are relative to the project, for example
// "/servers/{id}". The client prefixes them with
// "{endpoint}/project/{project_id}".
//
// Behaviour worth knowing:
//   - GET requests are retried with exponential backoff on network errors,
//     HTTP 429 and HTTP 5xx. Writes (POST/PUT/DELETE) are never retried: the
//     caller re-reads the object and decides what to do.
//   - Non-2xx responses become *APIError. Use IsNotFound(err) to detect a
//     missing object; see its documentation for the cases it covers.
//   - The Authorization header and request bodies are never logged.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-log/tflog"
)

const (
	// DefaultEndpoint is the AI-Cloud VPS API base URL (without /project/{id}).
	DefaultEndpoint = "https://api.ai-cloud.iic.nchc.org.tw/vps/api/v1"
	// DefaultVRMEndpoint is the AI-Cloud VRM (image registry) API base URL.
	DefaultVRMEndpoint = "https://api.ai-cloud.iic.nchc.org.tw/vrm/api/v1"

	DefaultHTTPTimeout  = 60 * time.Second
	DefaultPollInterval = 5 * time.Second
	DefaultMaxRetries   = 4
)

// Config configures a Client. Only ProjectID and APIKey are required.
type Config struct {
	// Endpoint is the VPS API base URL. Default DefaultEndpoint.
	Endpoint string
	// VRMEndpoint is the VRM API base URL. Default: Endpoint with "/vps/"
	// replaced by "/vrm/", or DefaultVRMEndpoint when Endpoint is empty.
	VRMEndpoint string
	ProjectID   string
	APIKey      string
	// HTTPTimeout bounds a single HTTP request. Default DefaultHTTPTimeout.
	HTTPTimeout time.Duration
	// PollInterval is the delay between polls in the Wait* helpers.
	// Default DefaultPollInterval.
	PollInterval time.Duration
	// MaxRetries is the number of retries for GET requests. Default
	// DefaultMaxRetries. Set to a negative value to disable retries.
	MaxRetries int
	// RetryBaseDelay is the first backoff delay (doubles each retry).
	// Default 1s.
	RetryBaseDelay time.Duration
	// Version is used in the User-Agent: terraform-provider-iic/<Version>.
	Version string
	// HTTPClient overrides the HTTP client (tests). Its Timeout is left as is.
	HTTPClient *http.Client
}

// Client talks to the IIC VPS and VRM APIs for one project.
type Client struct {
	vpsBase        string // {endpoint}/project/{id}
	vrmBase        string
	apiKey         string
	userAgent      string
	http           *http.Client
	maxRetries     int
	retryBaseDelay time.Duration

	// PollInterval is used by the Wait* helpers.
	PollInterval time.Duration
	ProjectID    string
}

// New validates cfg and returns a Client.
func New(cfg Config) (*Client, error) {
	if cfg.ProjectID == "" {
		return nil, errors.New("iic client: project_id is required")
	}
	if cfg.APIKey == "" {
		return nil, errors.New("iic client: api_key is required")
	}
	endpoint := strings.TrimRight(cfg.Endpoint, "/")
	if endpoint == "" {
		endpoint = DefaultEndpoint
	}
	vrm := strings.TrimRight(cfg.VRMEndpoint, "/")
	if vrm == "" {
		if strings.Contains(endpoint, "/vps/") {
			vrm = strings.Replace(endpoint, "/vps/", "/vrm/", 1)
		} else {
			vrm = DefaultVRMEndpoint
		}
	}
	hc := cfg.HTTPClient
	if hc == nil {
		t := cfg.HTTPTimeout
		if t <= 0 {
			t = DefaultHTTPTimeout
		}
		hc = &http.Client{
			Timeout: t,
			// The API answers "/floatingips/" with a 301 to "/floatingips".
			// Go would replay a redirected POST as a GET; refuse to follow
			// redirects for writes so a write is never silently changed.
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) > 0 && via[0].Method != http.MethodGet {
					return http.ErrUseLastResponse
				}
				if len(via) >= 5 {
					return errors.New("stopped after 5 redirects")
				}
				return nil
			},
		}
	}
	poll := cfg.PollInterval
	if poll <= 0 {
		poll = DefaultPollInterval
	}
	retries := cfg.MaxRetries
	if retries == 0 {
		retries = DefaultMaxRetries
	} else if retries < 0 {
		retries = 0
	}
	base := cfg.RetryBaseDelay
	if base <= 0 {
		base = time.Second
	}
	version := cfg.Version
	if version == "" {
		version = "dev"
	}
	return &Client{
		vpsBase:        endpoint + "/project/" + cfg.ProjectID,
		vrmBase:        vrm + "/project/" + cfg.ProjectID,
		apiKey:         cfg.APIKey,
		userAgent:      "terraform-provider-iic/" + version,
		http:           hc,
		maxRetries:     retries,
		retryBaseDelay: base,
		PollInterval:   poll,
		ProjectID:      cfg.ProjectID,
	}, nil
}

// APIError is returned for any non-2xx response.
type APIError struct {
	StatusCode int
	Method     string
	Path       string // project-relative path, e.g. /servers/{id}
	Body       string // raw response body (the API's error JSON)
	// Code and Message are parsed from the IIC error body
	// {"errorCode":15000001,"message":"record not found[...]"} when present.
	Code    int64
	Message string
}

func (e *APIError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = strings.TrimSpace(e.Body)
		if len(msg) > 500 {
			msg = msg[:500] + "..."
		}
	}
	return fmt.Sprintf("IIC API %s %s: HTTP %d: %s", e.Method, e.Path, e.StatusCode, msg)
}

// Not-found error codes observed on the live API (2026-12-19).
const (
	codeVPSRecordNotFound = 15000001 // VPS: "record not found[Server not found, (GET:id=...)]"
	codeVRMNotFound       = 12000006 // VRM: "repository (<id>) not found"
)

// IsNotFound reports whether the object the request addressed does not exist.
//
// Observed live behaviour: every VPS GET/sub-resource on an unknown or
// malformed ID returns HTTP 404 {"errorCode":15000001,"message":"record not
// found[<Kind> not found, ...]"}; VRM repositories return 404 errorCode
// 12000006. The documentation only lists 400/500 for most VPS operations, so to
// be tolerant this also returns true for a 400 or 500 whose errorCode is one of
// those codes or whose message contains "not found" / "does not exist" /
// "no such". It returns false for 403 (VRM returns 403 "read only for users of
// other projects" for an unknown tag ID; that is ambiguous and is not treated as
// not-found).
func (e *APIError) IsNotFound() bool {
	if e == nil {
		return false
	}
	if e.StatusCode == http.StatusNotFound {
		return true
	}
	if e.StatusCode != http.StatusBadRequest && e.StatusCode < 500 {
		return false
	}
	if e.Code == codeVPSRecordNotFound || e.Code == codeVRMNotFound {
		return true
	}
	m := strings.ToLower(e.Message + " " + e.Body)
	return strings.Contains(m, "not found") || strings.Contains(m, "does not exist") || strings.Contains(m, "no such")
}

// IsNotFound reports whether err (or an error it wraps) is an *APIError for a
// missing object. See (*APIError).IsNotFound.
func IsNotFound(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.IsNotFound()
}

// StatusCode returns the HTTP status of an *APIError in err's chain, or 0.
func StatusCode(err error) int {
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.StatusCode
	}
	return 0
}

type service int

const (
	vps service = iota
	vrm
)

// do performs one API call. path is project-relative and may include a query
// string. body, if non-nil, is JSON-encoded. out, if non-nil, receives the
// decoded JSON response (an empty body leaves it untouched).
func (c *Client) do(ctx context.Context, svc service, method, path string, body, out any) error {
	base := c.vpsBase
	if svc == vrm {
		base = c.vrmBase
	}
	url := base + path

	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encoding %s %s request: %w", method, path, err)
		}
	}

	attempts := 1
	if method == http.MethodGet {
		attempts += c.maxRetries
	}
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			delay := c.retryBaseDelay << (attempt - 1)
			tflog.Debug(ctx, "iic: retrying GET", map[string]any{"path": path, "attempt": attempt, "delay": delay.String(), "error": lastErr.Error()})
			select {
			case <-ctx.Done():
				return fmt.Errorf("%w (last error: %v)", ctx.Err(), lastErr)
			case <-time.After(delay):
			}
		}
		retry, err := c.once(ctx, method, path, url, payload, out)
		if err == nil {
			return nil
		}
		lastErr = err
		if !retry || ctx.Err() != nil {
			return err
		}
	}
	return lastErr
}

// once performs a single HTTP exchange. retry reports whether a GET may be
// retried after this error.
func (c *Client) once(ctx context.Context, method, path, url string, payload []byte, out any) (retry bool, err error) {
	var rd io.Reader
	if payload != nil {
		rd = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		return false, fmt.Errorf("building %s %s request: %w", method, path, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	start := time.Now()
	resp, err := c.http.Do(req)
	if err != nil {
		// Network error (no response). Safe to retry only for GET; the caller
		// decides via the attempt count.
		tflog.Debug(ctx, "iic: request failed", map[string]any{"method": method, "path": path, "error": err.Error()})
		return true, fmt.Errorf("IIC API %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(resp.Body)
	tflog.Debug(ctx, "iic: request", map[string]any{"method": method, "path": path, "status": resp.StatusCode, "duration_ms": time.Since(start).Milliseconds()})
	if readErr != nil {
		return true, fmt.Errorf("IIC API %s %s: reading response: %w", method, path, readErr)
	}

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		ae := &APIError{StatusCode: resp.StatusCode, Method: method, Path: path, Body: string(raw)}
		var eb struct {
			ErrorCode int64  `json:"errorCode"`
			Message   string `json:"message"`
		}
		if json.Unmarshal(raw, &eb) == nil {
			ae.Code, ae.Message = eb.ErrorCode, eb.Message
		}
		retryable := resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests
		// A 5xx that says "not found" is a definitive answer, not a blip.
		if ae.IsNotFound() {
			retryable = false
		}
		return retryable, ae
	}

	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return false, fmt.Errorf("IIC API %s %s: decoding response: %w", method, path, err)
		}
	}
	return false, nil
}
