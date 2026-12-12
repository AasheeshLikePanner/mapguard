package contract

import (
	"sync"
	"time"

	"mapguard/internal/snapshot"
)

// NormalizationVersion must be bumped whenever normalizeDetail's reading of a
// payload changes. Cache entries and persisted index files are both keyed by
// it, so a bump retires every result produced by an older rule set.
const NormalizationVersion = "1"

// Cache reuses validated map-detail normalization between snapshots, between
// comparisons, and — when opened with OpenCache — between invocations. An entry
// is addressed by the requested map key as well as the payload digest: the same
// bytes requested under a different key is a conflict, not a hit. It is safe for
// concurrent use and bounded, so a long-lived process cannot grow without end.
type Cache struct {
	mu      sync.Mutex
	entries map[string]cachedDetail
	order   []string
	parsed  int
	reused  int
	index   *Index
}

type cachedDetail struct {
	mapPtr   *Map
	problems []Problem
}

// NewCache returns an empty in-memory cache.
func NewCache() *Cache {
	return &Cache{entries: map[string]cachedDetail{}}
}

// OpenCache returns a Cache that also persists validated results under dir, so
// later invocations skip re-normalizing payloads they have already seen. A
// missing, corrupt or stale index is ignored; it never changes a report.
func OpenCache(dir string) (*Cache, error) {
	ix, err := openIndex(dir)
	if err != nil {
		return nil, err
	}
	c := NewCache()
	c.index = ix
	return c, nil
}

// Close persists what this cache validated. Ignoring the error costs only the
// next run's speedup, never this run's result.
func (c *Cache) Close() error {
	if c == nil {
		return nil
	}
	return c.index.flush()
}

// Stats reports how many payloads were parsed and how many were served from
// memory or the persisted index. It exists so a caller can show what was
// actually reused.
type Stats struct {
	Parsed int
	Reused int
}

func (c *Cache) Stats() Stats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return Stats{Parsed: c.parsed, Reused: c.reused}
}

// detail normalizes one map-detail observation, reusing an earlier result when
// the requested key and payload digest match. Evidence is re-stamped with the
// capture the observation belongs to, so a reused map never cites another
// capture's id.
func (c *Cache) detail(obs snapshot.Observation, data []byte, captureID string) (*Map, []Problem) {
	if c == nil {
		m, problems := normalizeDetail(obs, data, "")
		return restamp(m, captureID, obs.FetchedAt), problems
	}
	usable := obs.SHA256 != "" && obs.MapKey != ""
	if usable {
		key := NormalizationVersion + "\x00" + obs.SHA256 + "\x00" + obs.MapKey
		if hit, ok := c.lookup(key); ok {
			return restamp(hit.mapPtr, captureID, obs.FetchedAt), hit.problems
		}
		if rec, ok := c.index.get(obs.SHA256, obs.MapKey); ok {
			c.remember(key, rec)
			return restamp(rec.Map, captureID, obs.FetchedAt), rec.Problems
		}
	}
	m, problems := normalizeDetail(obs, data, "")
	if usable {
		c.store(NormalizationVersion+"\x00"+obs.SHA256+"\x00"+obs.MapKey, obs.SHA256, obs.MapKey, m, problems)
	}
	return restamp(m, captureID, obs.FetchedAt), problems
}

func (c *Cache) lookup(key string) (cachedDetail, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	hit, ok := c.entries[key]
	if ok {
		c.reused++
	}
	return hit, ok
}

func (c *Cache) store(key, digest, mapKey string, m *Map, problems []Problem) {
	c.mu.Lock()
	c.insertLocked(key, cachedDetail{mapPtr: m, problems: problems})
	c.parsed++
	c.mu.Unlock()
	if m != nil {
		c.index.put(digest, mapKey, m, problems)
	}
}

// remember records a result that came from the index, counting it as reuse
// rather than a parse.
func (c *Cache) remember(key string, rec indexRecord) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.insertLocked(key, cachedDetail{mapPtr: rec.Map, problems: rec.Problems})
	c.reused++
}

func (c *Cache) insertLocked(key string, hit cachedDetail) {
	if _, exists := c.entries[key]; !exists {
		c.order = append(c.order, key)
		c.trimLocked()
	}
	c.entries[key] = hit
}

// trimLocked drops the oldest insertions so a long-lived process stays bounded.
func (c *Cache) trimLocked() {
	for len(c.order) > maxEntries {
		delete(c.entries, c.order[0])
		c.order = c.order[1:]
	}
}

// restamp returns m with its evidence attributed to the observation now being
// served. Both the capture id and the fetch time travel with the request, not
// with the payload: a reused map would otherwise cite the capture and moment
// that first normalized these exact bytes. Nested actions and parameters are
// shared: normalization is the only writer, and it has finished by the time a
// map is cached.
func restamp(m *Map, captureID string, fetchedAt time.Time) *Map {
	if m == nil || (m.Evidence.CaptureID == captureID && m.Evidence.FetchedAt.Equal(fetchedAt)) {
		return m
	}
	clone := *m
	clone.Evidence.CaptureID = captureID
	clone.Evidence.FetchedAt = fetchedAt
	return &clone
}
