package snapshot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Fixed public metadata origins. A Request can never redirect the client to a
// different origin, so these are the only hosts MapGuard talks to.
const (
	DefaultAPIOrigin = "https://mcp.agentweb.us"
	DefaultWebOrigin = "https://www.agentweb.us"
	DefaultMCPOrigin = "https://mcp.agentweb.us"

	DefaultBodyLimit        = 8 << 20
	DefaultOpenAPIBodyLimit = 16 << 20
	DefaultMaxDepth         = 128
)

// HTTPSource performs one bounded public GET per Fetch. Retries, rate limiting
// and response-size limits live here; scheduling and coverage live in Capture.
type HTTPSource struct {
	APIOrigin string
	WebOrigin string
	MCPOrigin string

	Client           *http.Client
	Every            time.Duration
	MaxAttempts      int
	AttemptTimeout   time.Duration
	BodyLimit        int64
	OpenAPIBodyLimit int64
	MaxDepth         int
	UserAgent        string

	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error

	mu       sync.Mutex
	next     time.Time
	cooldown time.Time
}

// NewHTTPSource returns the production configuration: 2 requests/second,
// 4 retryable failures including the first attempt, 15s per attempt.
func NewHTTPSource() *HTTPSource {
	return &HTTPSource{
		APIOrigin:        DefaultAPIOrigin,
		WebOrigin:        DefaultWebOrigin,
		MCPOrigin:        DefaultMCPOrigin,
		Client:           &http.Client{CheckRedirect: refuseRedirect},
		Every:            500 * time.Millisecond,
		MaxAttempts:      3,
		AttemptTimeout:   15 * time.Second,
		BodyLimit:        DefaultBodyLimit,
		OpenAPIBodyLimit: DefaultOpenAPIBodyLimit,
		MaxDepth:         DefaultMaxDepth,
		UserAgent:        EngineVersion + " (public metadata reader)",
		Now:              time.Now,
		Sleep:            sleepCtx,
	}
}

func refuseRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// Fetch makes one metadata request, retrying only transport failures, 408,
// 429 and 500/502/503/504. A 404 for map detail is returned as evidence, not
// an error, because absence is a claim a caller may want to inspect.
func (s *HTTPSource) Fetch(ctx context.Context, r Request) (Observation, error) {
	target, err := s.urlFor(r)
	if err != nil {
		return Observation{}, err
	}
	limit := s.BodyLimit
	if limit <= 0 {
		limit = DefaultBodyLimit
	}
	if r.Kind == KindOpenAPI {
		if s.OpenAPIBodyLimit > 0 {
			limit = s.OpenAPIBodyLimit
		} else {
			limit = DefaultOpenAPIBodyLimit
		}
	}
	depth := s.MaxDepth
	if depth <= 0 {
		depth = DefaultMaxDepth
	}
	maxAttempts := s.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 3
	}
	ua := s.UserAgent
	if ua == "" {
		ua = EngineVersion
	}

	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := s.wait(ctx); err != nil {
			return Observation{}, err
		}
		timeout := s.AttemptTimeout
		if timeout <= 0 {
			timeout = 15 * time.Second
		}
		attemptCtx, cancel := context.WithTimeout(ctx, timeout)
		req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, target, nil)
		if err != nil {
			cancel()
			return Observation{}, fmt.Errorf("%s: build request: %w", r, err)
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", ua)

		client := s.Client
		if client == nil {
			client = &http.Client{CheckRedirect: refuseRedirect}
		}
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			if ctx.Err() != nil {
				return Observation{}, ctx.Err()
			}
			lastErr = fmt.Errorf("%s: %w", r, err)
			if attempt == maxAttempts {
				break
			}
			if err := s.sleep(ctx, s.backoff(attempt, target)); err != nil {
				return Observation{}, err
			}
			continue
		}

		body, readErr := readBounded(resp.Body, limit)
		resp.Body.Close()
		contentType := resp.Header.Get("Content-Type")
		etag := resp.Header.Get("ETag")
		status := resp.StatusCode
		cancel()

		obs := Observation{
			Kind:        r.Kind,
			SourceURL:   target,
			Status:      status,
			ContentType: contentType,
			FetchedAt:   s.now().UTC(),
			Attempts:    attempt,
			ETag:        etag,
			MapKey:      r.MapKey,
			Cursor:      r.Cursor,
			Limit:       r.Limit,
			Payload:     body,
		}
		if readErr != nil {
			if errors.Is(readErr, errBodyTooLarge) {
				return Observation{}, fmt.Errorf("%s: %w", r, readErr)
			}
			lastErr = fmt.Errorf("%s: read body: %w", r, readErr)
			if attempt == maxAttempts {
				break
			}
			if err := s.sleep(ctx, s.backoff(attempt, target)); err != nil {
				return Observation{}, err
			}
			continue
		}

		switch {
		case status == http.StatusOK:
			if err := ValidateJSON(body, depth); err != nil {
				return Observation{}, fmt.Errorf("%s: %w", r, err)
			}
			return obs, nil
		case status == http.StatusNotFound && r.Kind == KindMapDetail:
			return obs, nil
		case retryableStatus(status):
			lastErr = fmt.Errorf("%s: HTTP %d", r, status)
			delay := s.backoff(attempt, target)
			if d, ok := parseRetryAfter(resp.Header.Get("Retry-After"), s.now()); ok {
				delay = d
			}
			if status == http.StatusTooManyRequests {
				s.setCooldown(s.now().Add(delay))
			}
			if attempt == maxAttempts {
				break
			}
			if deadline, ok := ctx.Deadline(); ok && s.now().Add(delay).After(deadline) {
				return Observation{}, fmt.Errorf("%s: retry delay %s exceeds the capture deadline", r, delay)
			}
			if err := s.sleep(ctx, delay); err != nil {
				return Observation{}, err
			}
		default:
			return Observation{}, fmt.Errorf("%s: HTTP %d: %s", r, status, snippet(body))
		}
	}
	return Observation{}, fmt.Errorf("%s: gave up after %d attempts: %v", r, maxAttempts, lastErr)
}

// urlFor builds only the documented public metadata URLs.
func (s *HTTPSource) urlFor(r Request) (string, error) {
	switch r.Kind {
	case KindMapDetail:
		if err := ValidateMapKey(r.MapKey); err != nil {
			return "", err
		}
		// PathEscape turns the whole key into one path segment, so the
		// encoded separators in "ikea.com/de/de" survive as %2F.
		return s.apiOrigin() + "/api/sites/" + url.PathEscape(r.MapKey), nil
	case KindSitesList:
		limit := r.Limit
		if limit <= 0 {
			limit = DefaultLimit
		}
		if limit > 100 {
			return "", fmt.Errorf("sites-list limit %d exceeds the published maximum of 100", limit)
		}
		q := url.Values{}
		q.Set("limit", strconv.Itoa(limit))
		if r.Cursor != "" {
			q.Set("cursor", r.Cursor)
		}
		return s.apiOrigin() + "/api/sites?" + q.Encode(), nil
	case KindOpenAPI:
		return s.webOrigin() + "/openapi.json", nil
	case KindMCPTools:
		return s.mcpOrigin() + "/.well-known/mcp/tools.json", nil
	default:
		return "", fmt.Errorf("unsupported source kind %q", r.Kind)
	}
}

func (s *HTTPSource) apiOrigin() string {
	if s.APIOrigin != "" {
		return strings.TrimSuffix(s.APIOrigin, "/")
	}
	return DefaultAPIOrigin
}

func (s *HTTPSource) webOrigin() string {
	if s.WebOrigin != "" {
		return strings.TrimSuffix(s.WebOrigin, "/")
	}
	return DefaultWebOrigin
}

func (s *HTTPSource) mcpOrigin() string {
	if s.MCPOrigin != "" {
		return strings.TrimSuffix(s.MCPOrigin, "/")
	}
	return DefaultMCPOrigin
}

func (s *HTTPSource) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *HTTPSource) sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	if s.Sleep != nil {
		return s.Sleep(ctx, d)
	}
	return sleepCtx(ctx, d)
}

// wait enforces the shared request rate and any 429 cooldown.
func (s *HTTPSource) wait(ctx context.Context) error {
	every := s.Every
	if every <= 0 {
		every = 500 * time.Millisecond
	}
	s.mu.Lock()
	now := s.now()
	at := s.next
	if s.cooldown.After(at) {
		at = s.cooldown
	}
	if at.Before(now) {
		at = now
	}
	s.next = at.Add(every)
	s.mu.Unlock()
	if d := at.Sub(now); d > 0 {
		return s.sleep(ctx, d)
	}
	return nil
}

func (s *HTTPSource) setCooldown(at time.Time) {
	s.mu.Lock()
	if at.After(s.cooldown) {
		s.cooldown = at
	}
	s.mu.Unlock()
}

// backoff is exponential with a deterministic jitter so identical inputs
// produce identical reports.
func (s *HTTPSource) backoff(attempt int, target string) time.Duration {
	base := 500 * time.Millisecond << (attempt - 1)
	jitter := time.Duration((attempt*137+len(target))%250) * time.Millisecond
	return base + jitter
}

// ValidateMapKey rejects keys that are empty, unreasonably long, padded or
// contain control characters. Reserved characters are encoded, not rejected.
func ValidateMapKey(key string) error {
	if key == "" {
		return errors.New("empty map key")
	}
	if len(key) > 255 {
		return fmt.Errorf("map key %q is longer than 255 bytes", key)
	}
	if strings.TrimSpace(key) != key {
		return fmt.Errorf("map key %q has leading or trailing whitespace", key)
	}
	if strings.HasPrefix(key, "/") {
		return fmt.Errorf("map key %q must not start with a slash", key)
	}
	for _, r := range key {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("map key %q contains control characters", key)
		}
	}
	return nil
}

var errBodyTooLarge = errors.New("response body exceeds the configured cap")

func readBounded(r io.Reader, limit int64) ([]byte, error) {
	var buf bytes.Buffer
	n, err := io.Copy(&buf, io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if n > limit {
		return nil, fmt.Errorf("%w (%d bytes)", errBodyTooLarge, limit)
	}
	return buf.Bytes(), nil
}

func retryableStatus(status int) bool {
	switch status {
	case http.StatusRequestTimeout, http.StatusTooManyRequests,
		http.StatusInternalServerError, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

func parseRetryAfter(value string, now time.Time) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if seconds, err := strconv.Atoi(value); err == nil {
		if seconds < 0 {
			return 0, false
		}
		return time.Duration(seconds) * time.Second, true
	}
	if at, err := http.ParseTime(value); err == nil {
		d := at.Sub(now)
		if d < 0 {
			d = 0
		}
		return d, true
	}
	return 0, false
}

func snippet(body []byte) string {
	const max = 160
	text := strings.TrimSpace(string(body))
	if len(text) > max {
		text = text[:max] + "..."
	}
	return strconv.Quote(text)
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
