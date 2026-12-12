// Package replay validates saved or synthetic AgentWeb responses against an
// explicit consumer policy. It has no transport: a case can never reach a site,
// a provider or an execution endpoint.
package replay

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"mapguard/internal/contract"
	"mapguard/internal/snapshot"
)

// Decisions are MapGuard-local labels. They are not claimed provider enums.
const (
	ReportedComplete = "reported_complete"
	NotComplete      = "not_complete"
	CorrectInput     = "correct_input"
	Reconnect        = "reconnect"
	HumanAction      = "human_action"
	Wait             = "wait"
	Stop             = "stop"
	Uncertain        = "uncertain"
	UnknownDecision  = "unknown"
)

var decisionLabels = map[string]bool{
	ReportedComplete: true, NotComplete: true, CorrectInput: true, Reconnect: true,
	HumanAction: true, Wait: true, Stop: true, Uncertain: true, UnknownDecision: true,
}

// Case is one recorded or synthetic response plus the decision a consumer must
// reach. Origin "synthetic" is never presented as real traffic.
type Case struct {
	ID         string          `json:"id"`
	Origin     string          `json:"origin"`
	Protocol   string          `json:"protocol"`
	Status     int             `json:"status,omitempty"`
	ActionKind string          `json:"action_kind,omitempty"`
	Intent     string          `json:"intent,omitempty"`
	Payload    json.RawMessage `json:"payload"`
	Expected   string          `json:"expected"`
	Rationale  string          `json:"rationale,omitempty"`
	Source     string          `json:"source,omitempty"`
}

// CaseResult is the observed decision for one case.
type CaseResult struct {
	ID        string `json:"id"`
	Origin    string `json:"origin"`
	Protocol  string `json:"protocol"`
	Expected  string `json:"expected"`
	Observed  string `json:"observed"`
	Pass      bool   `json:"pass"`
	Reason    string `json:"reason"`
	Rationale string `json:"rationale,omitempty"`
}

// Report is the replay result, rendered as text or JSON.
type Report struct {
	EngineVersion string             `json:"engine_version"`
	Command       string             `json:"command"`
	Cases         []CaseResult       `json:"cases"`
	Findings      []contract.Finding `json:"findings"`
	Passed        int                `json:"passed"`
	Failed        int                `json:"failed"`
	Unknown       bool               `json:"unknown"`
}

// File is the on-disk replay case collection.
type File struct {
	FormatVersion int    `json:"format_version"`
	Note          string `json:"note,omitempty"`
	Cases         []Case `json:"cases"`
}

func LoadFile(path string) ([]Case, error) {
	blob, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("replay: %w", err)
	}
	var file File
	if err := json.Unmarshal(blob, &file); err != nil {
		return nil, fmt.Errorf("replay: %s: %w", path, err)
	}
	if file.FormatVersion != 1 {
		return nil, fmt.Errorf("replay: %s: unsupported case format version %d", path, file.FormatVersion)
	}
	return file.Cases, nil
}

// CheckCases evaluates every case. It performs no I/O beyond the cases it was
// given: the same cases always produce the same report.
func CheckCases(cases []Case) Report {
	r := Report{EngineVersion: snapshot.EngineVersion, Command: "replay", Cases: make([]CaseResult, 0, len(cases))}
	if len(cases) == 0 {
		r.Unknown = true
		return r
	}
	for _, c := range cases {
		result := CaseResult{
			ID: c.ID, Origin: c.Origin, Protocol: c.Protocol,
			Expected: c.Expected, Rationale: c.Rationale,
		}
		obs, problem := observe(c)
		result.Observed = obs.Decision
		result.Reason = obs.Reason
		if problem != "" {
			r.Unknown = true
			result.Reason = problem + "; " + result.Reason
		}
		if !decisionLabels[c.Expected] {
			r.Unknown = true
			result.Reason = fmt.Sprintf("case declares expected decision %q, which is not a MapGuard label; ", c.Expected) + result.Reason
		}
		result.Pass = problem == "" && decisionLabels[c.Expected] && obs.Decision == c.Expected
		if result.Pass {
			r.Passed++
		} else {
			r.Failed++
		}
		r.Cases = append(r.Cases, result)
		if finding, ok := chargeFinding(c, obs); ok {
			r.Findings = append(r.Findings, finding)
		}
	}
	return r
}

// Blocking reports whether a replay assertion failed.
func (r Report) Blocking() bool { return r.Failed > 0 }

type observation struct {
	Decision   string
	Reason     string
	Charged    string
	HasCharge  bool
	ChargeUnit string
	Failed     bool
}

type envelope struct {
	OK             *bool         `json:"ok"`
	Result         *resultObject `json:"result"`
	Error          *errorObject  `json:"error"`
	CreditsCharged *json.Number  `json:"credits_charged"`
	Charged        *json.Number  `json:"charged"`
	ChargeUnit     string        `json:"charge_unit"`
}

type resultObject struct {
	Domain      string          `json:"domain"`
	Action      string          `json:"action"`
	MapVersion  string          `json:"map_version"`
	Outcome     *outcomeObject  `json:"outcome"`
	SafeToRetry *bool           `json:"safe_to_retry"`
	Data        json.RawMessage `json:"data"`
}

type outcomeObject struct {
	Status      string          `json:"status"`
	MissingStep string          `json:"missing_step"`
	Proof       json.RawMessage `json:"proof"`
	SafeToRetry *bool           `json:"safe_to_retry"`
}

type errorObject struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// observe classifies one response. It reports a problem string when the case
// itself is not a usable test, which makes the replay run inconclusive.
func observe(c Case) (observation, string) {
	problem := ""
	switch c.Protocol {
	case "rest", "mcp":
	default:
		problem = fmt.Sprintf("case protocol %q is not rest or mcp", c.Protocol)
	}
	switch c.ActionKind {
	case "", "read", "write":
	default:
		problem = fmt.Sprintf("case action_kind %q is not read or write", c.ActionKind)
	}

	body, err := envelopeBytes(c.Protocol, c.Payload)
	if err != nil {
		return observation{Decision: UnknownDecision, Reason: err.Error()}, problem
	}
	var env envelope
	if err := json.Unmarshal(body, &env); err != nil {
		return observation{Decision: UnknownDecision, Reason: "payload is not one JSON envelope: " + err.Error()}, problem
	}
	obs := observation{}
	if env.CreditsCharged != nil {
		obs.Charged = env.CreditsCharged.String()
		obs.HasCharge = true
	} else if env.Charged != nil {
		obs.Charged = env.Charged.String()
		obs.HasCharge = true
	}
	obs.ChargeUnit = env.ChargeUnit

	switch {
	case env.OK == nil:
		obs.Decision = UnknownDecision
		obs.Reason = "envelope has no ok flag"
		return obs, problem
	case *env.OK:
		if env.Error != nil {
			obs.Decision = UnknownDecision
			obs.Reason = "envelope claims success and carries an error object"
			return obs, problem
		}
		if env.Result == nil {
			obs.Decision = UnknownDecision
			obs.Reason = "success envelope has no result"
			return obs, problem
		}
		return observeSuccess(c, env.Result, obs), problem
	default:
		obs.Failed = true
		if env.Error == nil {
			obs.Decision = UnknownDecision
			obs.Reason = "failure envelope has no error object"
			return obs, problem
		}
		obs.Decision, obs.Reason = classifyError(c.ActionKind, env.Error)
		return obs, problem
	}
}

func observeSuccess(c Case, result *resultObject, obs observation) observation {
	if result.Domain == "" || result.Action == "" {
		obs.Decision = UnknownDecision
		obs.Reason = "success result does not name domain and action"
		return obs
	}
	if result.Outcome == nil {
		if c.ActionKind == "write" {
			obs.Decision = UnknownDecision
			obs.Reason = "a write returned no completion evidence; a bare success is not proof the job finished"
			return obs
		}
		obs.Decision = ReportedComplete
		obs.Reason = "read reported success as declared, with no advertised outcome limitation"
		return obs
	}
	switch result.Outcome.Status {
	case "complete":
		obs.Decision = ReportedComplete
		obs.Reason = "the published job outcome reports complete"
	case "partial", "unavailable":
		obs.Decision = NotComplete
		obs.Reason = "outcome status " + strconvQuote(result.Outcome.Status) + " is not completion"
		if step := result.Outcome.MissingStep; step != "" {
			obs.Reason += "; missing step: " + step
		}
		if retry := result.Outcome.SafeToRetry; retry != nil {
			obs.Reason += "; safe_to_retry=" + strconv.FormatBool(*retry) +
				" is eligibility, not authorization"
		} else if retry := result.SafeToRetry; retry != nil {
			obs.Reason += "; safe_to_retry=" + strconv.FormatBool(*retry) +
				" is eligibility, not authorization"
		}
	default:
		obs.Decision = UnknownDecision
		obs.Reason = "unrecognized outcome status " + strconvQuote(result.Outcome.Status)
	}
	return obs
}

// classifyError maps only codes published in the pinned OpenAPI 0.9.0 error
// enum. Anything else is unknown: MapGuard does not invent provider semantics.
func classifyError(kind string, e *errorObject) (string, string) {
	if e.Message == "" {
		return UnknownDecision, "error code " + strconvQuote(e.Code) + " carries no message"
	}
	switch e.Code {
	case "INVALID_PARAMS":
		return CorrectInput, "correct the input; no automatic retry"
	case "PARAM_UNRESOLVED":
		return CorrectInput, "ask for the exact choice or identifier; do not guess a candidate"
	case "AUTH_REQUIRED", "AUTH_MISCONFIGURED":
		return Reconnect, "reconnect or fix auth; no silent retry"
	case "SESSION_CHALLENGED", "SITE_LIMIT_REACHED":
		return Stop, "stop and follow the documented account-owner instructions"
	case "RATE_LIMITED":
		return Wait, "respect retry-after; a future read may retry, a write needs an explicit safe decision"
	case "INSUFFICIENT_CREDITS", "USAGE_CAP_EXCEEDED", "BILLING_ACCOUNT_RESTRICTED", "BILLING_UNAVAILABLE":
		return Stop, "stop or resolve billing; never pay or top up automatically"
	case "MAP_NOT_FOUND", "ACTION_NOT_FOUND":
		return Stop, "refresh discovery; the old contract may be stale and no substitution is allowed"
	case "PAYMENT_NOT_SUPPORTED":
		return Stop, "the capability is absent"
	case "PAYMENT_DECLINED":
		return HumanAction, "stop; a fresh human confirmation is required"
	case "TIMEOUT", "UPSTREAM_ERROR", "UPSTREAM_APP_ERROR", "PARSE_ERROR", "PAGE_CHANGED", "CURATED_MAP_STALE":
		if kind == "write" {
			return Uncertain, "the write outcome is uncertain; verify state before any retry and never infer a rollback"
		}
		return Wait, "upstream or contract failure; a read may be eligible for a bounded retry in the caller"
	default:
		return UnknownDecision, "error code " + strconvQuote(e.Code) + " is not in the pinned OpenAPI 0.9.0 enum; no decision is asserted"
	}
}

// envelopeBytes accepts the documented REST envelope and the MCP content
// wrapper around it.
func envelopeBytes(protocol string, payload json.RawMessage) ([]byte, error) {
	trimmed := bytes.TrimSpace(payload)
	if len(trimmed) == 0 {
		return nil, errors.New("payload is empty")
	}
	var probe struct {
		OK      *bool `json:"ok"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(trimmed, &probe); err != nil {
		return nil, fmt.Errorf("payload is not a JSON object: %w", err)
	}
	if probe.OK != nil {
		return trimmed, nil
	}
	if protocol == "mcp" && len(probe.Content) > 0 {
		for _, item := range probe.Content {
			if item.Type == "text" && strings.TrimSpace(item.Text) != "" {
				return []byte(item.Text), nil
			}
		}
		return nil, errors.New("MCP content holds no text block to interpret")
	}
	return nil, errors.New("payload is neither an ok envelope nor a readable MCP content list")
}

func chargeFinding(c Case, obs observation) (contract.Finding, bool) {
	if !obs.HasCharge || !obs.Failed {
		return contract.Finding{}, false
	}
	value, err := strconv.ParseFloat(obs.Charged, 64)
	if err != nil || value <= 0 {
		return contract.Finding{}, false
	}
	return contract.Finding{
		ID:         "REPLAY_FAILURE_CHARGED-" + c.ID,
		RuleID:     "REPLAY_FAILURE_CHARGED",
		Severity:   contract.Review,
		SourceKind: "replay",
		Before:     &contract.Snippet{Pointer: "/credits_charged", JSON: `{"credits_charged":` + obs.Charged + `,"charge_unit":` + strconvQuote(obs.ChargeUnit) + `}`},
		Explanation: "an action reported failure and a non-zero charge; the pinned contract does not establish a violation, so this needs human review" +
			chargeUnitNote(obs.ChargeUnit),
	}, true
}

func chargeUnitNote(unit string) string {
	if unit == "" {
		return "; no charge_unit was present, so the amount cannot be interpreted"
	}
	return "; charge_unit=" + unit
}

func strconvQuote(s string) string {
	out, err := json.Marshal(s)
	if err != nil {
		return `""`
	}
	return string(out)
}
