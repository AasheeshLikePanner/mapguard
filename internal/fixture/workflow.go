package fixture

import (
	"fmt"
	"strings"
)

// ConsumersJSON builds a synthetic consumer manifest over a catalogue that
// Catalogue produces. It is a workload, not a product surface, and it is emitted
// as the documented manifest JSON so the demonstration exercises the same parser
// a user's own file goes through.
//
// One call in ten targets the action that Catalogue's mutation changes, so the
// workload has both a concentrated dependency and a broad one. Half of those
// focused calls already send the added parameter, which is the case consumer
// impact analysis exists to separate from the calls that do not.
func ConsumersJSON(calls, maps, actions int) []byte {
	if maps <= 0 || actions <= 0 {
		calls = 0
	}
	var b strings.Builder
	b.WriteString(`{"workflows":[`)
	made := 0
	for wf := 0; made < calls; wf++ {
		if wf > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"id":"workflow-%05d","calls":[`, wf)
		for k := 0; k < 4 && made < calls; k++ {
			if k > 0 {
				b.WriteString(",")
			}
			writeCall(&b, made, maps, actions)
			made++
		}
		b.WriteString("]}")
	}
	if calls == 0 {
		b.WriteString(`{"id":"workflow-00000","calls":[]}`)
	}
	b.WriteString("]}")
	return []byte(b.String())
}

func writeCall(b *strings.Builder, i, maps, actions int) {
	if i%10 == 0 {
		// Half of the focused calls already send the input the candidate makes
		// required; the rest omit it. That difference is the whole point of the
		// demonstration, so it has to be real in the generated manifest.
		b.WriteString(`{"map":"map-0000.example.com","action":"action_00","inputs":[` +
			`{"name":"param_00","kind":"literal","value":"value"}`)
		if (i/10)%2 == 1 {
			b.WriteString(`,{"name":"param_extra","kind":"literal","value":"eu"}`)
		}
		b.WriteString(`]}`)
		return
	}
	fmt.Fprintf(b, `{"map":"map-%04d.example.com","action":"action_%02d","inputs":[{"name":"param_00","kind":"literal","value":"value"}]}`,
		i%maps, (i/maps)%actions)
}
