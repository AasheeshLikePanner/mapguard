package snapshot

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// ValidateJSON accepts exactly one JSON document, rejects duplicate object
// keys and caps nesting depth. Duplicate keys are rejected because a provider
// parser and a consumer parser may otherwise disagree about the contract.
func ValidateJSON(data []byte, maxDepth int) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()

	depth := 0
	documents := 0
	// Stack frames: a non-nil frame is an open object and remembers its keys.
	var stack []map[string]bool
	expectKey := false

	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("invalid JSON: %w", err)
		}
		if d, ok := tok.(json.Delim); ok {
			switch d {
			case '{':
				depth++
				if depth > maxDepth {
					return fmt.Errorf("invalid JSON: nesting deeper than %d", maxDepth)
				}
				stack = append(stack, map[string]bool{})
				expectKey = true
			case '[':
				depth++
				if depth > maxDepth {
					return fmt.Errorf("invalid JSON: nesting deeper than %d", maxDepth)
				}
				stack = append(stack, nil)
			case '}', ']':
				if len(stack) == 0 {
					return errors.New("invalid JSON: unbalanced closing delimiter")
				}
				stack = stack[:len(stack)-1]
				depth--
				expectKey = inObject(stack)
				if depth == 0 {
					documents++
				}
			}
			continue
		}
		if expectKey {
			key, ok := tok.(string)
			if !ok {
				return fmt.Errorf("invalid JSON: object key is not a string: %v", tok)
			}
			frame := stack[len(stack)-1]
			if frame[key] {
				return fmt.Errorf("invalid JSON: duplicate object key %q", key)
			}
			frame[key] = true
			expectKey = false
			continue
		}
		expectKey = inObject(stack)
		if len(stack) == 0 {
			documents++
		}
	}

	if len(stack) != 0 {
		return errors.New("invalid JSON: unterminated document")
	}
	if documents != 1 {
		return fmt.Errorf("invalid JSON: expected exactly one document, found %d", documents)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("invalid JSON: trailing data after document")
	}
	return nil
}

func inObject(stack []map[string]bool) bool {
	if len(stack) == 0 {
		return false
	}
	return stack[len(stack)-1] != nil
}
