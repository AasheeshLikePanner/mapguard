package snapshot

import "encoding/json"

// OptString, OptInt, OptBool and OptRaw keep "absent", "null" and a value
// apart. AgentWeb's public contract makes that difference meaningful, so no
// decoder here may collapse it into a Go zero value.
type OptString struct {
	Present bool
	Null    bool
	Value   string
}

func (o *OptString) UnmarshalJSON(b []byte) error {
	o.Present = true
	if string(b) == "null" {
		o.Null = true
		return nil
	}
	return json.Unmarshal(b, &o.Value)
}

func (o OptString) Known() bool { return o.Present && !o.Null }

type OptInt struct {
	Present bool
	Null    bool
	Value   int
}

func (o *OptInt) UnmarshalJSON(b []byte) error {
	o.Present = true
	if string(b) == "null" {
		o.Null = true
		return nil
	}
	return json.Unmarshal(b, &o.Value)
}

func (o OptInt) Known() bool { return o.Present && !o.Null }

type OptBool struct {
	Present bool
	Null    bool
	Value   bool
}

func (o *OptBool) UnmarshalJSON(b []byte) error {
	o.Present = true
	if string(b) == "null" {
		o.Null = true
		return nil
	}
	return json.Unmarshal(b, &o.Value)
}

func (o OptBool) Known() bool { return o.Present && !o.Null }

type OptRaw struct {
	Present bool
	Null    bool
	Raw     json.RawMessage
}

func (o *OptRaw) UnmarshalJSON(b []byte) error {
	o.Present = true
	if string(b) == "null" {
		o.Null = true
		return nil
	}
	o.Raw = append(json.RawMessage(nil), b...)
	return nil
}

func (o OptRaw) Known() bool { return o.Present && !o.Null && len(o.Raw) > 0 }
