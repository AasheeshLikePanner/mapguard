package contract

import (
	"fmt"
	"sort"
	"strings"
)

// Rule identifiers emitted by the single-snapshot audit.
const (
	RuleContractUnsupported         = "CONTRACT_UNSUPPORTED"
	RuleCaptureAnomaly              = "CAPTURE_ANOMALY"
	RuleCoverageIncomplete          = "COVERAGE_INCOMPLETE"
	RuleDeclaredActionCountMismatch = "DECLARED_ACTION_COUNT_MISMATCH"
	RuleMapPartialFlagMismatch      = "MAP_PARTIAL_FLAG_MISMATCH"
	RuleMapLoginFlagMismatch        = "MAP_LOGIN_FLAG_MISMATCH"
	RuleCatalogDetailMismatch       = "CATALOG_DETAIL_MISMATCH"
	RuleCatalogDuplicateMap         = "CATALOG_DUPLICATE_MAP"
	RuleMCPDuplicateTool            = "MCP_DUPLICATE_TOOL"
	RuleMCPAnnotationContradiction  = "MCP_ANNOTATION_CONTRADICTION"
	RuleMCPAnnotationsMissing       = "MCP_ANNOTATIONS_MISSING"
	RuleOpenAPIVersion              = "OPENAPI_VERSION"
	RuleProtocolIdempotency         = "PROTOCOL_IDEMPOTENCY_SEMANTICS"
)

func auditFindings(c Contract) []Finding {
	var out []Finding
	for _, problem := range c.Problems {
		out = append(out, newFinding(RuleContractUnsupported, Unknown, problem.MapKey, problem.Action, problem.Param,
			"map-detail", nil, nil, problem.Reason, ""))
	}
	if !c.Complete {
		out = append(out, newFinding(RuleCoverageIncomplete, Unknown, "", "", "", "snapshot", nil, nil,
			"the capture did not observe everything it was asked for, so absence and change are both unproven", ""))
	}
	for _, note := range c.Anomalies {
		out = append(out, newFinding(RuleCaptureAnomaly, Unknown, "", "", "", "snapshot", nil, nil, note, ""))
	}

	mapKeys := make([]string, 0, len(c.Maps))
	for key := range c.Maps {
		mapKeys = append(mapKeys, key)
	}
	sort.Strings(mapKeys)
	for _, key := range mapKeys {
		out = append(out, auditMap(c.Maps[key])...)
	}

	out = append(out, auditCatalogue(c)...)

	if c.MCP != nil {
		out = append(out, auditMCP(c.MCP)...)
	}
	if c.OpenAPI != nil {
		out = append(out, newFinding(RuleOpenAPIVersion, Info, "", "", "", "openapi", nil,
			snippetOf(c.OpenAPI.Evidence, pointer("info", "version"),
				`{"title":`+strconvString(c.OpenAPI.Title)+`,"version":`+strconvString(c.OpenAPI.Version)+`}`),
			"the REST wire contract is pinned by version and digest; it is an observed input, not a reason to infer runtime behaviour", ""))
	}
	if c.MCP != nil && c.OpenAPI != nil {
		for _, tool := range c.MCP.Tools {
			if tool.Name == "execute" && tool.Annotations["idempotentHint"] {
				out = append(out, newFinding(RuleProtocolIdempotency, Review, "", "", "", "mcp-tools",
					snippetOf(c.OpenAPI.Evidence, pointer("paths", "/execute"), `{"documented":"idempotency key protects against duplicate billing"}`),
					snippetOf(c.MCP.Evidence, pointer("tools", "execute", "annotations", "idempotentHint"), `{"idempotentHint":true}`),
					"the MCP tool annotation and the REST idempotency key differ in scope; a difference is material for retry policy but is not evidence of a double purchase", ""))
			}
		}
	}
	return out
}

func auditMap(m *Map) []Finding {
	var out []Finding
	declared := len(m.Actions)
	if m.ActionCount.Known() && m.ActionCount.Value != declared {
		out = append(out, newFinding(RuleDeclaredActionCountMismatch, Review, m.Key, "", "", "map-detail", nil,
			snippetOf(m.Evidence, pointer("action_count"),
				fmt.Sprintf(`{"action_count":%d,"actions":%d}`, m.ActionCount.Value, declared)),
			"the declared action count differs from the number of actions in the same detail", ""))
	}
	if m.Partial.Known() && m.Partial.Value != mapHasOutcome(m) {
		out = append(out, newFinding(RuleMapPartialFlagMismatch, Review, m.Key, "", "", "map-detail", nil,
			snippetOf(m.Evidence, pointer("partial"), boolString(m.Partial.Value)),
			fmt.Sprintf("the map-level partial flag says %t while %d action(s) publish an outcome; a producer lag is as likely as a defect", m.Partial.Value, declared),
			""))
	}
	if m.RequiresLogin.Known() && !m.RequiresLogin.Value {
		for _, name := range m.ActionOrder {
			if m.Actions[name].AuthProvider.Known() {
				out = append(out, newFinding(RuleMapLoginFlagMismatch, Review, m.Key, name, "", "map-detail", nil,
					snippetOf(m.Evidence, pointer("actions", name, "auth_provider"), strconvString(m.Actions[name].AuthProvider.Value)),
					"the action declares an account provider while the map-level sign-in flag is false; flags apply to some actions, so this is a question, not a verdict", ""))
				break
			}
		}
	}
	return out
}

func auditCatalogue(c Contract) []Finding {
	var out []Finding
	seen := map[string]bool{}
	for _, page := range c.Pages {
		for _, summary := range page.Maps {
			if seen[summary.Key] {
				out = append(out, newFinding(RuleCatalogDuplicateMap, Review, summary.Key, "", "", "sites-list", nil,
					snippetOf(summary.Evidence, pointer("maps", summary.Key), `{"map_key":`+strconvString(summary.Key)+`}`),
					"the catalogue lists the same map key on more than one row across pages", ""))
				continue
			}
			seen[summary.Key] = true
			detail, ok := c.Maps[summary.Key]
			if !ok {
				continue
			}
			var reasons []string
			if summary.Version.Known() && detail.Version.Known() && summary.Version.Value != detail.Version.Value {
				reasons = append(reasons, fmt.Sprintf("version %q vs %q", summary.Version.Value, detail.Version.Value))
			}
			if summary.ActionCount.Known() && summary.ActionCount.Value != len(detail.Actions) {
				reasons = append(reasons, fmt.Sprintf("action_count %d vs %d actions in detail", summary.ActionCount.Value, len(detail.Actions)))
			}
			if summary.RequiresLogin.Known() && detail.RequiresLogin.Known() && summary.RequiresLogin.Value != detail.RequiresLogin.Value {
				reasons = append(reasons, "requires_login differs")
			}
			if summary.Partial.Known() && detail.Partial.Known() && summary.Partial.Value != detail.Partial.Value {
				reasons = append(reasons, "partial differs")
			}
			if len(summary.Actions) > 0 && !sameStringSet(summary.Actions, detail.ActionOrder) {
				reasons = append(reasons, fmt.Sprintf("%d catalogue action names vs %d in detail", len(summary.Actions), len(detail.ActionOrder)))
			}
			if len(reasons) == 0 {
				continue
			}
			out = append(out, newFinding(RuleCatalogDetailMismatch, Review, summary.Key, "", "", "sites-list",
				snippetOf(summary.Evidence, pointer("maps", summary.Key),
					`{"version":`+strconvString(summary.Version.Value)+`,"action_count":`+fmt.Sprint(summary.ActionCount.Value)+`}`),
				snippetOf(detail.Evidence, pointer("version"),
					`{"version":`+strconvString(detail.Version.Value)+`,"action_count":`+fmt.Sprint(len(detail.Actions))+`}`),
				"catalogue summary and map detail disagree: "+strings.Join(reasons, "; ")+"; pages and details are not a transaction, so this is producer lag or a documented omission until proven otherwise", ""))
		}
	}
	return out
}

func auditMCP(m *MCPManifest) []Finding {
	var out []Finding
	counts := map[string]int{}
	missing := make([]string, 0, len(m.Tools))
	for _, tool := range m.Tools {
		counts[tool.Name]++
		if len(tool.Annotations) == 0 {
			missing = append(missing, tool.Name)
		}
		if tool.Annotations["readOnlyHint"] && tool.Annotations["destructiveHint"] {
			out = append(out, newFinding(RuleMCPAnnotationContradiction, Review, "", "", "", "mcp-tools", nil,
				snippetOf(m.Evidence, pointer("tools", tool.Name, "annotations"),
					`{"readOnlyHint":true,"destructiveHint":true}`),
				"the tool is annotated both read-only and destructive; one of the two annotations is wrong", ""))
		}
	}
	names := make([]string, 0, len(counts))
	for name := range counts {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if counts[name] > 1 {
			out = append(out, newFinding(RuleMCPDuplicateTool, Review, "", "", "", "mcp-tools", nil,
				snippetOf(m.Evidence, pointer("tools", name), fmt.Sprintf(`{"name":%s,"occurrences":%d}`, strconvString(name), counts[name])),
				"the manifest publishes the same tool name more than once; consumers that index by name cannot tell which entry is authoritative", ""))
		}
	}
	if len(missing) > 0 {
		out = append(out, newFinding(RuleMCPAnnotationsMissing, Info, "", "", "", "mcp-tools", nil,
			snippetOf(m.Evidence, pointer("tools"), jsonString(missing)),
			"some tools publish no annotations; absence is not a claim about behaviour", ""))
	}
	return out
}

func mapHasOutcome(m *Map) bool {
	for _, action := range m.Actions {
		if action.Outcome.Present {
			return true
		}
	}
	return false
}

func sameStringSet(a, b []string) bool {
	left := append([]string(nil), a...)
	right := append([]string(nil), b...)
	sort.Strings(left)
	sort.Strings(right)
	return sameStrings(left, right)
}
