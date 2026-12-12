package contract

import (
	"strings"
	"testing"
)

// FuzzDecodeConsumers checks that an arbitrary manifest either decodes into a
// consistent set of calls or is rejected with an error. It must never panic, and
// a decoded manifest must never contain a state the validator would refuse.
func FuzzDecodeConsumers(f *testing.F) {
	f.Add(`{"workflows":[]}`)
	f.Add(`{"workflows":[{"id":"w","calls":[]}]}`)
	f.Add(`{"workflows":[{"id":"w","calls":[{"map":"a","action":"b","inputs":[]}]}]}`)
	f.Add(`{"workflows":[{"id":"w","calls":[{"map":"a","action":"b","inputs":[` +
		`{"name":"q","kind":"literal","value":"v"}]}]}]}`)
	f.Add(`{"workflows":[{"id":"w","calls":[{"map":"a","action":"b","inputs":[` +
		`{"name":"q","kind":"dynamic"},{"name":"r","kind":"null"}]}]}]}`)
	f.Add(`{"workflows":null}`)
	f.Add(`{}`)

	f.Fuzz(func(t *testing.T, doc string) {
		got, err := DecodeConsumers(strings.NewReader(doc))
		if err != nil {
			return
		}
		for _, c := range got.Calls {
			if c.Workflow == "" || c.MapKey == "" || c.Action == "" {
				t.Fatalf("accepted a call with an empty identity: %+v", c)
			}
			seen := map[string]bool{}
			for _, in := range c.Inputs {
				if in.Name == "" {
					t.Fatalf("accepted an unnamed input in %+v", c)
				}
				if seen[in.Name] {
					t.Fatalf("accepted input %q twice in %+v", in.Name, c)
				}
				seen[in.Name] = true
				if !in.Kind.valid() {
					t.Fatalf("accepted input kind %q", in.Kind)
				}
				if in.Kind != ValueLiteral && in.Value != "" {
					t.Fatalf("accepted a literal value on a %s input", in.Kind)
				}
			}
		}
	})
}
