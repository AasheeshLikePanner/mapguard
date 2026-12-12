# Upstream proposal (not yet sent)

Status: draft. Nothing has been opened against AgentWeb-Labs/agentweb-mcp.
The brief says not to open a PR until maintainers confirm it is wanted, and to
lead with a reproduced finding rather than a feature list.

## What the public surfaces already do well

The public metadata is unusually complete for a consumer-side gate: map detail
carries `map_key`, `version`, per-action `kind`, `auth_provider`, `partial`
outcomes with `missing_step`, and per-parameter `required`/`description`/
`default`. Duplicate object keys and duplicate identities are absent from every
preserved capture. The MCP manifest annotates all 24 tools. None of this needed
workarounds.

## Two small, concrete observations

1. **Retry safety is described in prose, not declared as a schema field.**
   In OpenAPI 0.9.0 (`https://www.agentweb.us/openapi.json`, sha256
   `4c370f3f…`, retrieved 2026-12-12T17:46Z) the string `safe_to_retry`
   appears exactly twice, both inside `description` prose of
   `ExecuteErrorResponse.error.credits` and `…error.usage_cap`. Both of those
   are declared as bare `{"type":"object"}` with no `properties`, so neither
   field is machine-readable. `safe_to_retry` does not appear at all in
   `ExecuteResult` or in `SiteDirectoryActionOutcome` (whose only properties
   are `status` and `missing_step`). A consumer therefore cannot read retry
   safety from a success envelope without parsing English. Declaring it as a
   typed property would make "retry is eligible" distinguishable from "retry
   is authorized".

2. **Error codes used by client guidance are not in the pinned enum.**
   `ExecuteErrorResponse.error.code` declares 21 values. Checked individually
   against that enum, all seven of `KEY_REVOKED`, `KEY_SCOPE_BLOCKED`,
   `KEY_ORG_SEAT_REQUIRED`, `MEMBER_NOT_LINKED`, `APPROVAL_PENDING`,
   `DELEGATION_DENIED` and `ACTION_UNAVAILABLE` are absent, and each string
   occurs zero times anywhere in the document. Either the enum is behind the
   implementation, or client guidance is ahead of it. Publishing the
   authoritative list would remove a real source of consumer guesswork.

Both are documentation/schema observations from a single point in time. No
execution endpoint was called, so neither is a claim about runtime behaviour.

## Optional small check for the docs generator

`scripts/sync-tools.mjs` regenerates `TOOLS.md` from the manifest. A
`--check` mode that renders in memory and exits non-zero when the committed
file differs (without rewriting it) would make documentation drift visible in
CI with no other change. MapGuard deliberately does not ship a competing
renderer; it only compares exact tool names when a `TOOLS.md` is captured
alongside the manifest, and reports differences as possible drift.

## What MapGuard would offer as a companion

A consumer-side compatibility fixture: pin two map-detail observations, run the
comparator offline, and get per-identity findings with a symbolic witness for
the caller that breaks. It complements internal map maintenance rather than
replacing it: it cannot see website changes that never reach public metadata,
and it makes no claim about runtime behaviour.
