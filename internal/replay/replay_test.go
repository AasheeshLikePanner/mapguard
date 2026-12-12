package replay_test

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"mapguard/internal/contract"
	"mapguard/internal/replay"
)

func loadFixture(t *testing.T) []replay.Case {
	t.Helper()
	cases, err := replay.LoadFile(filepath.Join("..", "..", "testdata", "synthetic", "replay", "cases.json"))
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	if len(cases) < 20 {
		t.Fatalf("fixture holds %d cases, expected the full decision table", len(cases))
	}
	return cases
}

func TestFixtureCasesAllPass(t *testing.T) {
	report := replay.CheckCases(loadFixture(t))
	if report.Unknown {
		t.Fatalf("fixture was inconclusive: %+v", report.Cases)
	}
	for _, result := range report.Cases {
		if !result.Pass {
			t.Errorf("case %s expected %s, observed %s: %s", result.ID, result.Expected, result.Observed, result.Reason)
		}
	}
	if report.Failed != 0 || report.Passed != len(report.Cases) {
		t.Fatalf("passed=%d failed=%d", report.Passed, report.Failed)
	}
	if report.Blocking() {
		t.Fatal("a passing fixture reported blocking failures")
	}
}

func TestFailureWithChargeIsReviewableNotVerdict(t *testing.T) {
	report := replay.CheckCases(loadFixture(t))
	var found bool
	for _, finding := range report.Findings {
		if finding.RuleID != "REPLAY_FAILURE_CHARGED" {
			continue
		}
		found = true
		if finding.Severity != contract.Review {
			t.Fatalf("severity = %s, want REVIEW", finding.Severity)
		}
		if finding.SourceKind != "replay" {
			t.Fatalf("source kind = %q", finding.SourceKind)
		}
	}
	if !found {
		t.Fatal("a failed action with a non-zero charge produced no review finding")
	}
}

// TestEveryDocumentedErrorCodeHasADecision keeps the classifier honest against
// the pinned schema enum: none of these may fall through to unknown.
func TestEveryDocumentedErrorCodeHasADecision(t *testing.T) {
	codes := []string{
		"MAP_NOT_FOUND", "ACTION_NOT_FOUND", "INVALID_PARAMS", "PARAM_UNRESOLVED",
		"CURATED_MAP_STALE", "RATE_LIMITED", "UPSTREAM_ERROR", "UPSTREAM_APP_ERROR",
		"PAGE_CHANGED", "TIMEOUT", "PARSE_ERROR", "AUTH_REQUIRED", "AUTH_MISCONFIGURED",
		"SESSION_CHALLENGED", "SITE_LIMIT_REACHED", "PAYMENT_DECLINED",
		"PAYMENT_NOT_SUPPORTED", "INSUFFICIENT_CREDITS", "BILLING_ACCOUNT_RESTRICTED",
		"BILLING_UNAVAILABLE", "USAGE_CAP_EXCEEDED",
	}
	for _, code := range codes {
		payload, err := json.Marshal(map[string]any{
			"ok": false, "error": map[string]any{"code": code, "message": "documented failure"},
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, kind := range []string{"read", "write"} {
			report := replay.CheckCases([]replay.Case{{
				ID: "code-" + code + "-" + kind, Origin: "synthetic", Protocol: "rest",
				ActionKind: kind, Payload: payload, Expected: replay.UnknownDecision,
			}})
			observed := report.Cases[0].Observed
			if observed == replay.UnknownDecision {
				t.Errorf("%s (%s) fell through to unknown: %s", code, kind, report.Cases[0].Reason)
			}
		}
	}
}

func TestUndocumentedCodesStayUnknown(t *testing.T) {
	for _, code := range []string{"KEY_REVOKED", "KEY_SCOPE_BLOCKED", "KEY_ORG_SEAT_REQUIRED",
		"MEMBER_NOT_LINKED", "APPROVAL_PENDING", "DELEGATION_DENIED", "ACTION_UNAVAILABLE"} {
		payload, _ := json.Marshal(map[string]any{
			"ok": false, "error": map[string]any{"code": code, "message": "not in the pinned enum"},
		})
		report := replay.CheckCases([]replay.Case{{
			ID: code, Origin: "synthetic", Protocol: "rest", ActionKind: "read",
			Payload: payload, Expected: replay.UnknownDecision,
		}})
		if report.Cases[0].Observed != replay.UnknownDecision {
			t.Errorf("%s was classified as %s although it is not in the pinned enum", code, report.Cases[0].Observed)
		}
	}
}

func TestCaseProblemsMakeTheRunInconclusive(t *testing.T) {
	payload := json.RawMessage(`{"ok":true,"result":{"domain":"example.com","action":"a","map_version":"1","data":null}}`)
	report := replay.CheckCases([]replay.Case{
		{ID: "bad-label", Origin: "synthetic", Protocol: "rest", ActionKind: "read",
			Payload: payload, Expected: "definitely_fine"},
		{ID: "bad-protocol", Origin: "synthetic", Protocol: "grpc", ActionKind: "read",
			Payload: payload, Expected: replay.ReportedComplete},
	})
	if !report.Unknown {
		t.Fatal("invalid case declarations produced a conclusive replay run")
	}
	if report.Failed != 2 {
		t.Fatalf("failed = %d, want 2", report.Failed)
	}
}

func TestEmptyCaseListIsNotAPass(t *testing.T) {
	report := replay.CheckCases(nil)
	if !report.Unknown || report.Blocking() {
		t.Fatalf("empty replay: unknown=%t blocking=%t", report.Unknown, report.Blocking())
	}
}

// TestReplayCannotReachTheNetwork proves the seam: a payload that looks like a
// URL is interpreted as data, never fetched.
func TestReplayCannotReachTheNetwork(t *testing.T) {
	start := time.Now()
	report := replay.CheckCases([]replay.Case{{
		ID: "url-payload", Origin: "synthetic", Protocol: "rest", ActionKind: "read",
		Payload: json.RawMessage(`"https://example.com/api/sites"`), Expected: replay.UnknownDecision,
	}})
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("replay took %s, which suggests it waited on the network", elapsed)
	}
	if report.Cases[0].Observed != replay.UnknownDecision {
		t.Fatalf("observed = %s", report.Cases[0].Observed)
	}
}

func TestReportIsDeterministic(t *testing.T) {
	cases := loadFixture(t)
	first := replay.CheckCases(cases)
	second := replay.CheckCases(cases)
	if len(first.Cases) != len(second.Cases) {
		t.Fatal("case count drifted")
	}
	for i := range first.Cases {
		if first.Cases[i] != second.Cases[i] {
			t.Fatalf("case %d drifted", i)
		}
	}
}
