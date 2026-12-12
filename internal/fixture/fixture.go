// Package fixture builds the synthetic catalogue that MapGuard's benchmarks and
// demonstration run against. It is a workload, not a product surface.
package fixture

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"mapguard/internal/snapshot"
)

// Catalogue returns a map-detail payload per key, each holding actions actions
// of params parameters. The first changed maps carry one extra required
// parameter, so comparing two catalogues differs in exactly that many
// contracts and nowhere else.
func Catalogue(maps, actions, params, changed int) map[string]string {
	out := make(map[string]string, maps)
	for m := 0; m < maps; m++ {
		key := fmt.Sprintf("map-%04d.example.com", m)
		doc := map[string]any{
			"map_key": key, "host": key, "name": key,
			"version": "1.0.0", "action_count": actions,
			"requires_login": false, "connect_providers": []string{}, "partial": false,
		}
		list := make([]any, 0, actions)
		for a := 0; a < actions; a++ {
			action := map[string]any{
				"name": fmt.Sprintf("action_%02d", a),
				"kind": "read",
			}
			plist := make([]any, 0, params+1)
			for p := 0; p < params; p++ {
				plist = append(plist, map[string]any{
					"name":     fmt.Sprintf("param_%02d", p),
					"required": p == 0,
					"default":  json.Number(fmt.Sprint(p)),
				})
			}
			if m < changed && a == 0 {
				plist = append(plist, map[string]any{
					"name": "param_extra", "required": true,
				})
			}
			action["params"] = plist
			list = append(list, action)
		}
		doc["actions"] = list
		blob, err := json.Marshal(doc)
		if err != nil {
			panic(err)
		}
		out[key] = string(blob)
	}
	return out
}

// Write publishes a complete snapshot of the catalogue to dir. It goes through
// the same digest and manifest path as a real capture, so loading it exercises
// integrity verification.
func Write(dir, captureID string, maps, actions, params, changed int) error {
	details := Catalogue(maps, actions, params, changed)
	keys := make([]string, 0, len(details))
	for key := range details {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	stamp := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	m := snapshot.Manifest{
		FormatVersion: snapshot.FormatVersion,
		CaptureID:     captureID,
		SourceMode:    snapshot.ModeImport,
		Origin:        "synthetic",
		EngineVersion: snapshot.EngineVersion,
		StartedAt:     stamp,
		EndedAt:       stamp,
		Scope:         snapshot.Scope{Maps: keys},
		Coverage:      snapshot.Coverage{Status: snapshot.CoverageComplete},
	}
	raw := make(map[string][]byte, len(keys))
	for i, key := range keys {
		payload := []byte(details[key])
		sum := sha256.Sum256(payload)
		file := fmt.Sprintf("raw/%06d.json", i+1)
		m.Observations = append(m.Observations, snapshot.Observation{
			Kind: snapshot.KindMapDetail, Status: 200, MapKey: key, File: file,
			SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(payload)),
			SourceURL: "https://mcp.agentweb.us/api/sites/" + key,
			FetchedAt: stamp,
		})
		raw[file] = payload
	}
	return snapshot.Publish(dir, m, raw)
}
