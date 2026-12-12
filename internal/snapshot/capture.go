package snapshot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// Source is the single adapter seam: one bounded public fetch.
type Source interface {
	Fetch(ctx context.Context, r Request) (Observation, error)
}

const (
	DefaultLimit       = 100
	DefaultDeadline    = 2 * time.Minute
	DefaultMaxRequests = 200
	DefaultWorkers     = 4
	DefaultMaxPages    = 50
)

// Plan is what a capture is allowed to ask for.
type Plan struct {
	Maps        []string
	Scan        bool
	Limit       int
	MaxMaps     int
	MaxPages    int
	MaxRequests int
	Deadline    time.Duration
	Protocols   bool

	// ConfirmRemoval makes a 404 wait RemovalWait and re-GET, so only two
	// observations can confirm that a map is gone.
	ConfirmRemoval bool
	RemovalWait    time.Duration

	Workers int
	Now     func() time.Time
	Sleep   func(ctx context.Context, d time.Duration) error
}

func (p Plan) normalize() (Plan, error) {
	seen := make(map[string]bool, len(p.Maps))
	keys := make([]string, 0, len(p.Maps))
	for _, key := range p.Maps {
		if err := ValidateMapKey(key); err != nil {
			return p, fmt.Errorf("capture: %w", err)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		keys = append(keys, key)
	}
	sort.Strings(keys)
	p.Maps = keys

	if p.Scan {
		if p.MaxMaps <= 0 {
			return p, errors.New("capture: --scan requires an explicit --max-maps budget")
		}
		if p.Deadline <= 0 {
			return p, errors.New("capture: --scan requires an explicit --deadline budget")
		}
	}
	if p.Limit <= 0 {
		p.Limit = DefaultLimit
	}
	if p.Limit > 100 {
		return p, fmt.Errorf("capture: --limit must be between 1 and 100, got %d", p.Limit)
	}
	if p.Deadline <= 0 {
		p.Deadline = DefaultDeadline
	}
	if p.MaxRequests <= 0 {
		p.MaxRequests = DefaultMaxRequests
	}
	if p.Workers <= 0 {
		p.Workers = DefaultWorkers
	}
	if p.MaxPages <= 0 {
		p.MaxPages = DefaultMaxPages
	}
	if p.RemovalWait < 0 {
		return p, errors.New("capture: --removal-wait must not be negative")
	}
	return p, nil
}

func (p Plan) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p Plan) sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	if p.Sleep != nil {
		return p.Sleep(ctx, d)
	}
	return sleepCtx(ctx, d)
}

// Capture records public metadata and publishes an immutable snapshot. An
// inconclusive run still publishes, with Coverage marked incomplete; callers
// decide. MapGuard never promotes a partial capture to a green check.
func Capture(ctx context.Context, src Source, plan Plan, dir string) (Manifest, error) {
	p, err := plan.normalize()
	if err != nil {
		return Manifest{}, err
	}
	mode := ModeLive
	if m, ok := src.(interface{ SourceMode() string }); ok {
		mode = m.SourceMode()
	}
	origin := ""
	if o, ok := src.(interface{ Origin() string }); ok {
		origin = o.Origin()
	}

	started := p.now().UTC()
	cctx, cancel := context.WithTimeout(ctx, p.Deadline)
	defer cancel()

	col := &collector{src: src, plan: p, maxRequests: p.MaxRequests}

	keys := append([]string(nil), p.Maps...)
	scanComplete := true
	if p.Scan {
		scanned, anomalies, complete := col.scan(cctx)
		for _, note := range anomalies {
			col.note("%s", note)
		}
		scanComplete = complete
		keys = mergeKeys(keys, scanned)
	}
	if len(keys) == 0 {
		if scoped, ok := src.(interface{ MapKeys() []string }); ok {
			keys = scoped.MapKeys()
		}
	}
	sort.Strings(keys)
	if len(keys) == 0 && !p.Protocols {
		return Manifest{}, errors.New("capture: nothing to capture (give a map key, --scan, --protocols or an import index)")
	}

	states := make(map[string]*mapState, len(keys))
	for _, key := range keys {
		states[key] = &mapState{key: key, status: MapMissing}
	}
	if len(keys) > 0 {
		col.captureMaps(cctx, keys, states)
	}

	protocolErrors := col.captureProtocols(cctx)
	if extra, ok := src.(interface{ ExtraObservations() []Observation }); ok {
		col.addRecorded(extra.ExtraObservations())
	}
	observations := col.take()

	raw := make(map[string][]byte, len(observations))
	for _, obs := range observations {
		raw[obs.File] = obs.Payload
	}

	cov := Coverage{Status: CoverageComplete, Anomalies: col.takenAnomalies()}
	var reasons []string
	for _, key := range keys {
		st := states[key]
		cov.Maps = append(cov.Maps, MapCoverage{MapKey: key, Status: st.status, Absence: st.absence, Reason: st.reason})
		switch st.status {
		case MapObserved, MapAbsentConfirmed:
		default:
			reasons = append(reasons, fmt.Sprintf("%s %s: %s", key, st.status, st.detail()))
		}
	}
	if !scanComplete {
		reasons = append(reasons, "catalogue scan did not reach a null cursor")
	}
	reasons = append(reasons, protocolErrors...)
	if err := cctx.Err(); err != nil {
		reasons = append(reasons, "capture stopped: "+err.Error())
	}
	if len(reasons) > 0 {
		cov.Status = CoverageIncomplete
		cov.Reason = strings.Join(dedupe(reasons), "; ")
	}

	m := Manifest{
		FormatVersion: FormatVersion,
		SourceMode:    mode,
		Origin:        origin,
		EngineVersion: EngineVersion,
		StartedAt:     started,
		EndedAt:       p.now().UTC(),
		Scope: Scope{
			Maps:      keys,
			Scan:      p.Scan,
			Limit:     p.Limit,
			MaxMaps:   p.MaxMaps,
			MaxPages:  p.MaxPages,
			Protocols: p.Protocols,
		},
		Observations: observations,
		Coverage:     cov,
	}
	m.CaptureID = captureID(m)
	if err := Publish(dir, m, raw); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

type mapState struct {
	key      string
	status   string
	absence  int
	reason   string
	absentAt time.Time
}

func (m *mapState) detail() string {
	if m.reason != "" {
		return m.reason
	}
	return m.status
}

type collector struct {
	src         Source
	plan        Plan
	maxRequests int

	mu       sync.Mutex
	obs      []Observation
	requests int
	anomaly  []string
}

func (c *collector) fetch(ctx context.Context, r Request) (Observation, error) {
	c.mu.Lock()
	if c.requests >= c.maxRequests {
		c.mu.Unlock()
		return Observation{}, fmt.Errorf("request budget of %d exhausted before %s", c.maxRequests, r)
	}
	c.requests++
	c.mu.Unlock()

	obs, err := c.src.Fetch(ctx, r)
	if err != nil {
		return Observation{}, err
	}
	sum := sha256.Sum256(obs.Payload)
	obs.SHA256 = hex.EncodeToString(sum[:])
	obs.Bytes = int64(len(obs.Payload))
	if obs.FetchedAt.IsZero() {
		obs.FetchedAt = c.plan.now().UTC()
	}
	c.mu.Lock()
	c.obs = append(c.obs, obs)
	c.mu.Unlock()
	return obs, nil
}

func (c *collector) note(format string, args ...any) {
	c.mu.Lock()
	c.anomaly = append(c.anomaly, fmt.Sprintf(format, args...))
	c.mu.Unlock()
}

// addRecorded preserves observations an import recorded but the capture did
// not re-request, so their evidence reaches the manifest unchanged.
func (c *collector) addRecorded(list []Observation) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, obs := range list {
		if obs.SHA256 == "" {
			sum := sha256.Sum256(obs.Payload)
			obs.SHA256 = hex.EncodeToString(sum[:])
		}
		if obs.Bytes == 0 {
			obs.Bytes = int64(len(obs.Payload))
		}
		if obs.FetchedAt.IsZero() {
			obs.FetchedAt = c.plan.now().UTC()
		}
		c.obs = append(c.obs, obs)
	}
}

func (c *collector) takenAnomalies() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return dedupe(append([]string(nil), c.anomaly...))
}

func (c *collector) captureMaps(ctx context.Context, keys []string, states map[string]*mapState) {
	workers := c.plan.Workers
	if workers > len(keys) {
		workers = len(keys)
	}
	if workers <= 0 {
		return
	}
	jobs := make(chan string)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for key := range jobs {
				c.captureMap(ctx, states[key])
			}
		}()
	}
	for _, key := range keys {
		select {
		case jobs <- key:
		case <-ctx.Done():
			close(jobs)
			wg.Wait()
			return
		}
	}
	close(jobs)
	wg.Wait()
}

func (c *collector) captureMap(ctx context.Context, st *mapState) {
	first, err := c.fetch(ctx, Request{Kind: KindMapDetail, MapKey: st.key})
	if err == nil {
		err = c.recordDetail(ctx, st, first, false)
	}
	if err != nil {
		st.status = MapMissing
		st.reason = err.Error()
	}
}

func (c *collector) recordDetail(ctx context.Context, st *mapState, obs Observation, confirmation bool) error {
	switch obs.Status {
	case 200:
		st.status = MapObserved
		st.reason = ""
		return nil
	case 404:
		if confirmation {
			if gap := obs.FetchedAt.Sub(st.absentAt); gap < RemovalSeparation {
				st.status = MapAbsentUnconfirmed
				st.absence = 1
				st.reason = fmt.Sprintf("second 404 came %s after the first; not independent evidence", gap)
				return nil
			}
			st.status = MapAbsentConfirmed
			st.absence = 2
			st.reason = ""
			return nil
		}
		st.status = MapAbsentUnconfirmed
		st.absence = 1
		st.absentAt = obs.FetchedAt
		if !c.plan.ConfirmRemoval {
			st.reason = "single 404; removal is unconfirmed"
			return nil
		}
		if err := c.plan.sleep(ctx, c.plan.RemovalWait); err != nil {
			st.reason = "removal confirmation interrupted: " + err.Error()
			return nil
		}
		second, err := c.fetch(ctx, Request{Kind: KindMapDetail, MapKey: st.key})
		if err != nil {
			st.reason = "removal confirmation failed: " + err.Error()
			return nil
		}
		return c.recordDetail(ctx, st, second, true)
	default:
		return fmt.Errorf("unexpected HTTP %d for map detail", obs.Status)
	}
}

// scan walks the catalogue serially with opaque cursors. It never trusts the
// published total as proof of completeness.
func (c *collector) scan(ctx context.Context) (keys []string, anomalies []string, complete bool) {
	cursor := ""
	seenCursor := make(map[string]bool)
	seenKey := make(map[string]bool)

	for page := 1; page <= c.plan.MaxPages; page++ {
		obs, err := c.fetch(ctx, Request{Kind: KindSitesList, Limit: c.plan.Limit, Cursor: cursor})
		if err != nil {
			return keys, append(anomalies, fmt.Sprintf("sites-list page %d failed: %v", page, err)), false
		}
		if obs.Status != 200 {
			return keys, append(anomalies, fmt.Sprintf("sites-list page %d returned HTTP %d", page, obs.Status)), false
		}
		var doc struct {
			Count      OptInt    `json:"count"`
			NextCursor OptString `json:"next_cursor"`
			Maps       []struct {
				MapKey OptString `json:"map_key"`
			} `json:"maps"`
		}
		if err := json.Unmarshal(obs.Payload, &doc); err != nil {
			return keys, append(anomalies, fmt.Sprintf("sites-list page %d is not a readable page: %v", page, err)), false
		}
		if len(doc.Maps) == 0 && doc.NextCursor.Known() && doc.NextCursor.Value != "" {
			anomalies = append(anomalies, fmt.Sprintf("sites-list page %d is empty but reports a next cursor", page))
		}
		for _, entry := range doc.Maps {
			if !entry.MapKey.Known() || entry.MapKey.Value == "" {
				anomalies = append(anomalies, fmt.Sprintf("sites-list page %d has a map without a usable key", page))
				continue
			}
			if seenKey[entry.MapKey.Value] {
				anomalies = append(anomalies, fmt.Sprintf("duplicate map %q across catalogue pages", entry.MapKey.Value))
				continue
			}
			seenKey[entry.MapKey.Value] = true
			keys = append(keys, entry.MapKey.Value)
			if len(keys) >= c.plan.MaxMaps {
				return keys, append(anomalies, fmt.Sprintf("catalogue scan stopped at the %d map budget", c.plan.MaxMaps)), false
			}
		}
		next := doc.NextCursor
		if !next.Present || next.Null || next.Value == "" {
			return keys, anomalies, true
		}
		if seenCursor[next.Value] {
			return keys, append(anomalies, fmt.Sprintf("sites-list repeated cursor %q on page %d", next.Value, page)), false
		}
		seenCursor[next.Value] = true
		cursor = next.Value
	}
	return keys, append(anomalies, fmt.Sprintf("catalogue scan stopped at the %d page budget without a null cursor", c.plan.MaxPages)), false
}

func (c *collector) captureProtocols(ctx context.Context) []string {
	if !c.plan.Protocols {
		return nil
	}
	var problems []string
	for _, kind := range []Kind{KindOpenAPI, KindMCPTools} {
		obs, err := c.fetch(ctx, Request{Kind: kind})
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", kind, err))
			continue
		}
		if obs.Status != 200 {
			problems = append(problems, fmt.Sprintf("%s: HTTP %d", kind, obs.Status))
		}
	}
	return problems
}

// take assigns deterministic raw filenames and ordering, so the same inputs
// produce byte-identical manifests regardless of worker scheduling.
func (c *collector) take() []Observation {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := append([]Observation(nil), c.obs...)
	sort.SliceStable(out, func(i, j int) bool {
		left, right := out[i], out[j]
		if a, b := kindRank(left.Kind), kindRank(right.Kind); a != b {
			return a < b
		}
		if left.MapKey != right.MapKey {
			return left.MapKey < right.MapKey
		}
		if left.Cursor != right.Cursor {
			return left.Cursor < right.Cursor
		}
		if left.Status != right.Status {
			return left.Status < right.Status
		}
		return left.FetchedAt.Before(right.FetchedAt)
	})
	for i := range out {
		out[i].File = fmt.Sprintf("raw/%06d.json", i+1)
	}
	c.obs = out
	return out
}

func kindRank(k Kind) int {
	switch k {
	case KindSitesList:
		return 0
	case KindMapDetail:
		return 1
	case KindOpenAPI:
		return 2
	case KindMCPTools:
		return 3
	}
	return 4
}

func captureID(m Manifest) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00", m.SourceMode, m.Origin, strings.Join(m.Scope.Maps, ","))
	for _, obs := range m.Observations {
		fmt.Fprintf(h, "%s\x00%s\x00%s\x00%d\x00", obs.Kind, obs.SourceURL, obs.SHA256, obs.Status)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func mergeKeys(a, b []string) []string {
	seen := make(map[string]bool, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, key := range append(append([]string(nil), a...), b...) {
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, key)
	}
	return out
}

func dedupe(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}
