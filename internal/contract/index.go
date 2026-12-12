package contract

import (
	"bytes"
	"crypto/sha256"
	"encoding/gob"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// IndexFormatVersion guards the on-disk encoding. Bump it when indexRecord or
// indexBody changes shape, so an older file is discarded rather than misread.
const IndexFormatVersion = 1

// maxEntries bounds both the in-memory cache and the persisted index. A rolling
// catalogue revisits a bounded set of maps; anything older is re-parsed rather
// than kept forever.
const maxEntries = 8192

const indexMagic = "mapguard-index\n"

// indexBody is the encoded payload. The normalization version travels with the
// file so a rule change retires every stored result at once.
type indexBody struct {
	Format        int
	Normalization string
	Records       []indexRecord
}

type indexRecord struct {
	Digest   string
	MapKey   string
	Map      *Map
	Problems []Problem
}

// Index is a versioned, checksummed, bounded store of validated normalization
// results. It is an optimization only: a missing, stale or unreadable file
// costs re-parsing, never a different answer.
type Index struct {
	mu      sync.Mutex
	path    string
	entries map[string]indexRecord
	order   []string
	dirty   bool
	loaded  bool
	off     bool
}

// openIndex prepares dir's index. The file is not read until the index is
// enabled and first used, so a comparison that cannot benefit never pays for it.
func openIndex(dir string) (*Index, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("index: create %s: %w", dir, err)
	}
	return &Index{
		path:    filepath.Join(dir, fmt.Sprintf("contracts-%d-%s.idx", IndexFormatVersion, NormalizationVersion)),
		entries: map[string]indexRecord{},
	}, nil
}

// enable decides whether this run may use the index. Disabling it costs a
// re-parse and saves the load; it is only worth reading when the two catalogues
// share payloads.
func (ix *Index) enable(use bool) {
	if ix == nil {
		return
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	ix.off = !use
}

// load reads and verifies the index file once. A missing, unreadable, truncated,
// corrupt or stale file leaves an empty index: it is discarded, never repaired
// and never trusted.
func (ix *Index) load() {
	if ix.loaded {
		return
	}
	ix.loaded = true
	blob, err := os.ReadFile(ix.path)
	if err != nil {
		return
	}
	_, records, err := decodeIndex(blob)
	if err != nil {
		return
	}
	for _, rec := range records {
		if !recordConsistent(rec) {
			continue
		}
		key := indexKey(rec.Digest, rec.MapKey)
		if _, dup := ix.entries[key]; dup {
			continue
		}
		ix.entries[key] = rec
		ix.order = append(ix.order, key)
	}
	ix.trim()
}

// recordConsistent reports whether a record describes the identity it is filed
// under. A checksum proves the file was not damaged in transit; it does not prove
// the writer filed the record under the right key. Serving a map under another
// map's key would be a wrong-identity reuse, so such a record is dropped.
func recordConsistent(rec indexRecord) bool {
	if rec.Map == nil || rec.Digest == "" || rec.MapKey == "" {
		return false
	}
	return rec.Map.Key == rec.MapKey && rec.Map.Evidence.SHA256 == rec.Digest
}

// decodeIndex verifies the checksum and versions before trusting any record.
func decodeIndex(blob []byte) (indexBody, []indexRecord, error) {
	if len(blob) < len(indexMagic)+sha256.Size {
		return indexBody{}, nil, errors.New("index: truncated")
	}
	body := blob[:len(blob)-sha256.Size]
	sum := blob[len(blob)-sha256.Size:]
	want := sha256.Sum256(body)
	if !bytes.Equal(sum, want[:]) {
		return indexBody{}, nil, errors.New("index: checksum mismatch")
	}
	if !bytes.HasPrefix(body, []byte(indexMagic)) {
		return indexBody{}, nil, errors.New("index: bad magic")
	}
	var payload indexBody
	if err := gob.NewDecoder(bytes.NewReader(body[len(indexMagic):])).Decode(&payload); err != nil {
		return indexBody{}, nil, fmt.Errorf("index: decode: %w", err)
	}
	if payload.Format != IndexFormatVersion {
		return indexBody{}, nil, fmt.Errorf("index: format %d, want %d", payload.Format, IndexFormatVersion)
	}
	if payload.Normalization != NormalizationVersion {
		return indexBody{}, nil, fmt.Errorf("index: normalization %q, want %q", payload.Normalization, NormalizationVersion)
	}
	return payload, payload.Records, nil
}

func indexKey(digest, mapKey string) string { return digest + "\x00" + mapKey }

// get returns a stored result for exactly this payload under exactly this map
// key. Identical bytes requested as a different map is not a hit.
func (ix *Index) get(digest, mapKey string) (indexRecord, bool) {
	if ix == nil || digest == "" {
		return indexRecord{}, false
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if ix.off {
		return indexRecord{}, false
	}
	ix.load()
	rec, ok := ix.entries[indexKey(digest, mapKey)]
	return rec, ok
}

func (ix *Index) put(digest, mapKey string, m *Map, problems []Problem) {
	if ix == nil || digest == "" || m == nil {
		return
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if ix.off {
		return
	}
	ix.load()
	key := indexKey(digest, mapKey)
	if _, exists := ix.entries[key]; exists {
		return
	}
	ix.entries[key] = indexRecord{Digest: digest, MapKey: mapKey, Map: m, Problems: problems}
	ix.order = append(ix.order, key)
	ix.dirty = true
	ix.trim()
}

// trim enforces the bound by dropping the oldest insertions.
func (ix *Index) trim() {
	for len(ix.order) > maxEntries {
		oldest := ix.order[0]
		ix.order = ix.order[1:]
		delete(ix.entries, oldest)
	}
}

// flush writes the index atomically: a temporary file, a sync, then a rename, so
// an interrupted write leaves the previous index intact.
func (ix *Index) flush() error {
	if ix == nil {
		return nil
	}
	ix.mu.Lock()
	if ix.off || !ix.dirty || !ix.loaded {
		ix.mu.Unlock()
		return nil
	}
	records := make([]indexRecord, 0, len(ix.order))
	for _, key := range ix.order {
		if rec, ok := ix.entries[key]; ok {
			records = append(records, rec)
		}
	}
	path := ix.path
	ix.dirty = false
	ix.mu.Unlock()

	var buf bytes.Buffer
	buf.WriteString(indexMagic)
	err := gob.NewEncoder(&buf).Encode(indexBody{
		Format:        IndexFormatVersion,
		Normalization: NormalizationVersion,
		Records:       records,
	})
	if err != nil {
		return fmt.Errorf("index: encode: %w", err)
	}
	sum := sha256.Sum256(buf.Bytes())
	buf.Write(sum[:])

	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".index-*.tmp")
	if err != nil {
		return fmt.Errorf("index: create temporary file: %w", err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		tmp.Close()
		return fmt.Errorf("index: write: %w", err)
	}
	// No fsync: the index is derived data. A crash loses a speedup, never a
	// result, and the rename below still prevents a torn file from being read.
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("index: close: %w", err)
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("index: publish: %w", err)
	}
	return nil
}
