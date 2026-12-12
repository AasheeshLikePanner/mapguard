package snapshot

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Publish writes an immutable snapshot directory. It never overwrites an
// existing snapshot, writes the manifest last, and renames into place so a
// crash leaves only a temporary directory.
func Publish(dir string, m Manifest, raw map[string][]byte) error {
	if dir == "" {
		return errors.New("snapshot: empty output directory")
	}
	if _, err := os.Lstat(dir); err == nil {
		return fmt.Errorf("snapshot: %s already exists; snapshots are immutable", dir)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("snapshot: inspect %s: %w", dir, err)
	}
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return fmt.Errorf("snapshot: create %s: %w", parent, err)
	}
	tmp, err := os.MkdirTemp(parent, filepath.Base(dir)+".tmp-")
	if err != nil {
		return fmt.Errorf("snapshot: create temporary directory: %w", err)
	}
	published := false
	defer func() {
		if !published {
			os.RemoveAll(tmp)
		}
	}()

	if err := os.Mkdir(filepath.Join(tmp, "raw"), 0o755); err != nil {
		return fmt.Errorf("snapshot: create raw directory: %w", err)
	}
	for _, obs := range m.Observations {
		if err := validRelFile(obs.File); err != nil {
			return err
		}
		payload, ok := raw[obs.File]
		if !ok {
			return fmt.Errorf("snapshot: manifest references %s but no payload was supplied", obs.File)
		}
		if err := verifyPayload(obs, payload); err != nil {
			return err
		}
		if err := writeSync(filepath.Join(tmp, filepath.FromSlash(obs.File)), payload); err != nil {
			return err
		}
	}
	blob, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("snapshot: encode manifest: %w", err)
	}
	blob = append(blob, '\n')
	if err := writeSync(filepath.Join(tmp, "manifest.json"), blob); err != nil {
		return err
	}
	syncDir(filepath.Join(tmp, "raw"))
	syncDir(tmp)
	if err := os.Rename(tmp, dir); err != nil {
		return fmt.Errorf("snapshot: publish %s: %w", dir, err)
	}
	published = true
	syncDir(parent)
	return nil
}

// Load reads a snapshot, rejecting unknown formats, traversal, symlinks and
// any raw file whose bytes do not match the recorded size and digest.
func Load(dir string) (Snapshot, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return Snapshot{}, fmt.Errorf("snapshot: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return Snapshot{}, fmt.Errorf("snapshot: %s is not a directory", dir)
	}
	manifestPath := filepath.Join(dir, "manifest.json")
	mf, err := os.Lstat(manifestPath)
	if err != nil {
		return Snapshot{}, fmt.Errorf("snapshot: read manifest: %w", err)
	}
	if mf.Mode()&os.ModeSymlink != 0 || !mf.Mode().IsRegular() {
		return Snapshot{}, fmt.Errorf("snapshot: %s: manifest.json is not a regular file", dir)
	}
	rawDir := filepath.Join(dir, "raw")
	rf, err := os.Lstat(rawDir)
	if err != nil {
		return Snapshot{}, fmt.Errorf("snapshot: %s: %w", dir, err)
	}
	if rf.Mode()&os.ModeSymlink != 0 || !rf.IsDir() {
		return Snapshot{}, fmt.Errorf("snapshot: %s: raw/ is not a real directory", dir)
	}
	blob, err := os.ReadFile(manifestPath)
	if err != nil {
		return Snapshot{}, fmt.Errorf("snapshot: read manifest: %w", err)
	}
	var m Manifest
	if err := json.Unmarshal(blob, &m); err != nil {
		return Snapshot{}, fmt.Errorf("snapshot: %s: decode manifest: %w", dir, err)
	}
	if m.FormatVersion != FormatVersion {
		return Snapshot{}, fmt.Errorf("snapshot: %s: unsupported format version %d (want %d)", dir, m.FormatVersion, FormatVersion)
	}
	if m.Coverage.Status != CoverageComplete && m.Coverage.Status != CoverageIncomplete {
		return Snapshot{}, fmt.Errorf("snapshot: %s: unknown coverage status %q", dir, m.Coverage.Status)
	}
	raw := make(map[string][]byte, len(m.Observations))
	for _, obs := range m.Observations {
		if err := validRelFile(obs.File); err != nil {
			return Snapshot{}, fmt.Errorf("snapshot: %s: %w", dir, err)
		}
		if _, dup := raw[obs.File]; dup {
			return Snapshot{}, fmt.Errorf("snapshot: %s: two observations share %s", dir, obs.File)
		}
		full := filepath.Join(dir, filepath.FromSlash(obs.File))
		fi, err := os.Lstat(full)
		if err != nil {
			return Snapshot{}, fmt.Errorf("snapshot: %s: %w", dir, err)
		}
		if !fi.Mode().IsRegular() {
			return Snapshot{}, fmt.Errorf("snapshot: %s: %s is not a regular file", dir, obs.File)
		}
		data, err := os.ReadFile(full)
		if err != nil {
			return Snapshot{}, fmt.Errorf("snapshot: %s: %w", dir, err)
		}
		if err := verifyPayload(obs, data); err != nil {
			return Snapshot{}, fmt.Errorf("snapshot: %s: %s: %w", dir, obs.File, err)
		}
		raw[obs.File] = data
	}
	return Snapshot{Dir: dir, Manifest: m, Raw: raw}, nil
}

func verifyPayload(obs Observation, payload []byte) error {
	if obs.Bytes != 0 && int64(len(payload)) != obs.Bytes {
		return fmt.Errorf("%s: size %d does not match recorded %d", obs.File, len(payload), obs.Bytes)
	}
	if obs.SHA256 != "" {
		sum := sha256.Sum256(payload)
		if got := hex.EncodeToString(sum[:]); got != obs.SHA256 {
			return fmt.Errorf("%s: sha256 %s does not match recorded %s", obs.File, got, obs.SHA256)
		}
	}
	return nil
}

func validRelFile(name string) error {
	if name == "" {
		return errors.New("snapshot: empty raw filename")
	}
	if path.IsAbs(name) || filepath.IsAbs(name) || strings.Contains(name, `\`) {
		return fmt.Errorf("snapshot: raw filename %q must be relative", name)
	}
	if path.Clean(name) != name {
		return fmt.Errorf("snapshot: raw filename %q is not clean", name)
	}
	if name == ".." || strings.HasPrefix(name, "../") {
		return fmt.Errorf("snapshot: raw filename %q escapes the snapshot", name)
	}
	rest := strings.TrimPrefix(name, "raw/")
	if rest == name || rest == "" {
		return fmt.Errorf("snapshot: raw filename %q must live under raw/", name)
	}
	if strings.Contains(rest, "/") {
		return fmt.Errorf("snapshot: raw filename %q must be one component under raw/", name)
	}
	return nil
}

func writeSync(name string, data []byte) error {
	f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("snapshot: create %s: %w", name, err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return fmt.Errorf("snapshot: write %s: %w", name, err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("snapshot: sync %s: %w", name, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("snapshot: close %s: %w", name, err)
	}
	return nil
}

// syncDir flushes directory entries where the platform supports it.
func syncDir(dir string) {
	f, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = f.Sync()
	_ = f.Close()
}
