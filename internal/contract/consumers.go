package contract

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
)

// ValueKind is how a consumer supplies one input. Absence is represented by not
// listing the input at all; these three cover the present forms. Keeping them
// apart matters: a null is not a literal, and a value resolved at runtime is not
// evidence of anything except that the name will be sent.
type ValueKind string

const (
	ValueLiteral ValueKind = "literal"
	ValueDynamic ValueKind = "dynamic"
	ValueNull    ValueKind = "null"
)

func (k ValueKind) valid() bool {
	switch k {
	case ValueLiteral, ValueDynamic, ValueNull:
		return true
	}
	return false
}

// Input is one named argument a call supplies, or null, or a runtime value.
type Input struct {
	Name  string
	Kind  ValueKind
	Value string
}

// Call is one invocation a known workflow makes against the catalogue today.
type Call struct {
	Workflow string
	MapKey   string
	Action   string
	Inputs   []Input
}

// Consumers is the set of known calls a change is measured against.
type Consumers struct {
	Calls []Call
}

// LoadConsumers reads a consumer manifest from path.
func LoadConsumers(path string) (Consumers, error) {
	f, err := os.Open(path)
	if err != nil {
		return Consumers{}, fmt.Errorf("consumers: %w", err)
	}
	defer f.Close()
	return DecodeConsumers(f)
}

type rawConsumers struct {
	Workflows []rawWorkflow `json:"workflows"`
}

type rawWorkflow struct {
	ID    string    `json:"id"`
	Calls []rawCall `json:"calls"`
}

type rawCall struct {
	Map    string     `json:"map"`
	Action string     `json:"action"`
	Inputs []rawInput `json:"inputs"`
}

type rawInput struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

// DecodeConsumers reads and validates a consumer manifest. Unknown fields are
// rejected: a misspelled "inputs" would otherwise mean "supplies nothing" and
// silently misclassify every call in that file.
func DecodeConsumers(r io.Reader) (Consumers, error) {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	var doc rawConsumers
	if err := dec.Decode(&doc); err != nil {
		return Consumers{}, fmt.Errorf("consumers: %w", err)
	}
	out := Consumers{}
	seenWorkflow := make(map[string]bool, len(doc.Workflows))
	for wi, wf := range doc.Workflows {
		if wf.ID == "" {
			return Consumers{}, fmt.Errorf("consumers: workflow %d has no id", wi+1)
		}
		if seenWorkflow[wf.ID] {
			return Consumers{}, fmt.Errorf("consumers: workflow %q is declared twice", wf.ID)
		}
		seenWorkflow[wf.ID] = true
		for ci, call := range wf.Calls {
			where := fmt.Sprintf("consumers: workflow %q call %d", wf.ID, ci+1)
			if call.Map == "" {
				return Consumers{}, fmt.Errorf("%s: no map", where)
			}
			if call.Action == "" {
				return Consumers{}, fmt.Errorf("%s: no action", where)
			}
			inputs := make([]Input, 0, len(call.Inputs))
			seen := make(map[string]bool, len(call.Inputs))
			for _, in := range call.Inputs {
				if in.Name == "" {
					return Consumers{}, fmt.Errorf("%s: an input has no name", where)
				}
				if seen[in.Name] {
					return Consumers{}, fmt.Errorf("%s: input %q is supplied twice", where, in.Name)
				}
				seen[in.Name] = true
				kind := ValueKind(in.Kind)
				if !kind.valid() {
					return Consumers{}, fmt.Errorf("%s: input %q has kind %q (want literal, dynamic or null)", where, in.Name, in.Kind)
				}
				if kind != ValueLiteral && in.Value != "" {
					return Consumers{}, fmt.Errorf("%s: input %q is %s and cannot also carry a literal value", where, in.Name, kind)
				}
				inputs = append(inputs, Input{Name: in.Name, Kind: kind, Value: in.Value})
			}
			out.Calls = append(out.Calls, Call{
				Workflow: wf.ID,
				MapKey:   call.Map,
				Action:   call.Action,
				Inputs:   inputs,
			})
		}
	}
	return out, nil
}

// input returns the named input a call supplies.
func input(call Call, name string) (Input, bool) {
	for _, in := range call.Inputs {
		if in.Name == name {
			return in, true
		}
	}
	return Input{}, false
}
