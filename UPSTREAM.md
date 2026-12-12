# Notes on AgentWeb's public contracts

While building MapGuard, I went through AgentWeb's public Action Map metadata,
MCP manifest and REST specification. Two things stood out that I think are worth
clarifying for clients consuming the API.

Both observations come from the preserved
[OpenAPI 0.9.0 capture](testdata/captured/raw/openapi.json), not from live action
execution. The [capture index](testdata/captured/index.json) records the source
and digest.

Source: `https://www.agentweb.us/openapi.json`
Captured: 2026-12-12 17:07:14 UTC

## 1. Retry safety is not declared as a typed field

The REST documentation describes a partial execution outcome with a
`safe_to_retry` value.

In the captured specification, `safe_to_retry` appears in the descriptions of
`ExecuteErrorResponse.error.credits` and
`ExecuteErrorResponse.error.usage_cap`. It is not declared as a property in
those objects or in the execution result schema. The site directory outcome
schema only exposes `status` and `missing_step`.

It would help clients if the execution response explicitly declared whether a
retry is safe, when that information is available. A client still needs to check
authorization separately before repeating a write.

To inspect the relevant schemas:

```sh
spec=testdata/captured/raw/openapi.json

jq '.components.schemas.ExecuteResult.properties.outcome' "$spec"
jq '.components.schemas.SiteDirectoryActionOutcome.properties' "$spec"
jq '.components.schemas.ExecuteErrorResponse.properties.error.properties | {credits, usage_cap}' "$spec"
grep -n 'safe_to_retry' "$spec"
```

## 2. Documented error codes are missing from the enum

The REST documentation also mentions these seven errors, but none appears in the
captured `ExecuteErrorResponse.error.code` enum:

- `KEY_REVOKED`
- `KEY_SCOPE_BLOCKED`
- `KEY_ORG_SEAT_REQUIRED`
- `MEMBER_NOT_LINKED`
- `APPROVAL_PENDING`
- `DELEGATION_DENIED`
- `ACTION_UNAVAILABLE`

The captured enum contains 21 codes. You can check it with:

```sh
jq -r '.components.schemas.ExecuteErrorResponse.properties.error.properties.code.enum[]' \
  testdata/captured/raw/openapi.json
```

Keeping this list in sync with the client documentation would make it easier for
consumers to distinguish errors that need a new connection, approval, or a
different action from transient failures.

## A small documentation check

The public MCP repository already has `scripts/sync-tools.mjs` for generating
`TOOLS.md` from the manifest. A `--check` mode could render in memory and fail CI
when the committed document is out of date. I haven't tested that against the
upstream `TOOLS.md` here.

These are schema and documentation observations, not confirmed runtime bugs. I
have not opened an upstream issue or PR.
