# MapGuard

MapGuard is an external consumer-side compatibility gate for
[AgentWeb](https://agentweb.us) Action Maps. It snapshots the publicly observable
execution contract, compares revisions, explains which existing caller breaks,
and replays deterministic response fixtures offline.

It never executes an action, needs no API key, and never writes to a
third-party site. It reads public metadata only:
`GET /api/sites`, `GET /api/sites/{map_key}`, `openapi.json` and the MCP tool
manifest.

## What this repository actually contains

Preserved real captures live in `testdata/captured/`. They were taken read-only
on 2026-12-12 from `mcp.agentweb.us` and `www.agentweb.us`; each entry records
its URL, status, content type, UTC time, byte length and SHA-256 in
`testdata/captured/index.json`. No execution endpoint was called.

| Observation | Value in the preserved capture |
| --- | --- |
| Maps with a full detail | `asos.com`, `1800contacts.com`, `1800flowers.com`, `1015.com`, `ikea.com/de/de` |
| Catalogue size reported by page 1 | `total: 2463`, `total_sites: 2454`, `next_cursor` opaque |
| Regional key | `ikea.com/de/de`, escaped as `/api/sites/ikea.com%2Fde%2Fde` |
| Login-required maps | `1800contacts.com`, `1800flowers.com`, `ikea.com/de/de` |
| Maps advertising `partial` | `asos.com` (checkout actions stop before payment) |
| Outcome enum observed | `{status: partial, missing_step}` only |
| REST wire contract | OpenAPI 3.1.0, `info.version` `0.9.0` |
| MCP manifest | 24 tools, all annotated, `idempotentHint`/`readOnlyHint`/`destructiveHint`/`openWorldHint` |
| Absence shape | HTTP 404 with `{"error":"not_found"}` |

Three wire details are implemented as observed, not as assumed:

1. Action inputs are published as `params`, not `parameters`.
2. `outcome` is present only when an action cannot do its whole job; absent
   means no advertised limitation.
3. The pinned OpenAPI error enum has 21 codes. It does **not** contain
   `KEY_REVOKED`, `KEY_SCOPE_BLOCKED`, `KEY_ORG_SEAT_REQUIRED`,
   `MEMBER_NOT_LINKED`, `APPROVAL_PENDING`, `DELEGATION_DENIED` or
   `ACTION_UNAVAILABLE`, which consumer guidance cites. Replay reports
   those as `unknown` rather than inventing a decision.

**No real-world discrepancy is claimed.** The audit of the real capture yields
no breaking or review finding; the only finding is the pinned OpenAPI version.
A live re-capture of three of those maps on the same day also produced no
contract change. Every breaking finding in the demo comes from an explicitly
labelled synthetic mutation. `UPSTREAM.md` holds an unsent draft proposal for
two schema/documentation questions and one optional docs-generator check; no
issue or pull request has been opened.

## Usage

```sh
go build -o mapguard ./cmd/mapguard

# 1. real baseline from the preserved evidence (offline, no network)
./mapguard capture --import testdata/captured/index.json --protocols --out snapshots/base

# 2. real public-contract audit
./mapguard audit --snapshot snapshots/base

# 3. explicitly synthetic regression demonstration
./mapguard capture --import testdata/synthetic/mutations/index.json --out snapshots/mutated
./mapguard check --base snapshots/base --candidate snapshots/mutated

# 4. incomplete capture: exit 2, no false removals
./mapguard capture --import testdata/synthetic/incomplete/index.json --out snapshots/incomplete
./mapguard check --base snapshots/base --candidate snapshots/incomplete

# 5. confirmed removal: two 404s, exit 1
./mapguard capture --import testdata/captured/index.json --map 1015.com --out snapshots/one
./mapguard capture --import testdata/synthetic/removal/index.json --map 1015.com \
  --confirm-removals --removal-wait 0s --out snapshots/gone
./mapguard check --base snapshots/one --candidate snapshots/gone

# 6. offline replay of the consumer decision table
./mapguard replay --cases testdata/synthetic/replay/cases.json
```

Live capture works too, with explicit keys and the published rate:

```sh
./mapguard capture --map asos.com --map ikea.com/de/de --out snapshots/live
```

`--scan` is opt-in and refuses to run without explicit `--max-maps` and
`--deadline` budgets.

Exit codes: `0` pass, `1` conclusive blocking finding or replay assertion
failure, `2` invalid input / operational failure / required UNKNOWN or
incomplete evidence, `130` interrupted. Precedence is interruption >
inconclusive > blocking > pass. `--format json` writes one versioned object to
stdout while diagnostics stay on stderr.

## What it compares

Identity is exactly `(map_key, action.name, param.name)`. Nothing is grouped by
host, case-folded or "renamed". Rules are evaluated only on observed fields;
an unchanged contract is never claimed as proof of unchanged website behaviour.

BREAKING: action removed, parameter removed, parameter added as explicitly
required, optional became required, read became write, account provider added
or changed, outcome worsened, confirmed map removal. Each carries a symbolic
witness such as `{query: <query>}  // omits region`.

REVIEW: defaults changed/added/removed, write became read, auth removed,
map-level `requires_login`/provider/`partial` changes, missing-step text
changes, unchanged map version with semantic movement, catalogue/detail
disagreement, MCP annotation contradictions.

INFO: additive changes, version bumps, description text, new unknown fields.
UNKNOWN: unsupported shapes, duplicate identities, unrecognised outcome
statuses, unconfirmed absence, incomplete capture. UNKNOWN never turns into a
green check.

## Evidence rules that matter

- A map detail is compared only when the map key and the required fields are
  readable. Unsupported shapes are scoped UNKNOWN, not silently skipped.
- A single 404 is not a removal. Removal needs two observations: `--confirm-removals`
  re-GETs after `--removal-wait`, and only then is `MAP_REMOVED` emitted. The two
  404s must be separate fetches at least one second apart; evidence recorded at
  the same instant is one cached response and stays unconfirmed.
- A recorded 404 carried in an import index is preserved as evidence even when
  its key is outside the capture scope, so absence is reported as
  "absent, unconfirmed" with its 404 observation rather than as "no evidence".
- A missing map in a partial catalogue never yields mass removals. The capture
  publishes `coverage: incomplete` and the check exits 2.
- Snapshots are immutable directories: raw bytes first, manifest last,
  `fsync`, then rename. Loading verifies format, size and SHA-256; the manifest
  and `raw/` must be real files and directories, and symlinks, nested raw paths
  and traversal are refused.
- A capture asked for nothing refuses to publish at all. An empty scope can
  never produce a `complete` snapshot, so `capture` with no map, no `--scan`,
  no `--protocols` and no import exits 2 and leaves no directory behind.
- Response bodies are capped (8 MiB, 16 MiB for OpenAPI), JSON nesting at 128,
  duplicate object keys rejected, 2 requests/second, 4 detail workers, three
  attempts, `Retry-After` respected, redirects refused. A digest is an integrity
  check, not proof of provider authenticity.

## Scope limits

No browser, proxy, workflow orchestration, self-healing maps, LLM-generated
tests, dashboard, database or queue. No checkout or login automation. MapGuard
cannot detect a website change that is absent from public metadata, and it does
not infer merchant side effects, billing internals or proof authenticity from a
mocked response. Full JSON Schema subsumption is out of scope; the OpenAPI
document is pinned as an observed input, not re-derived.

## Tests

```sh
go test ./...
go test -race ./...
go vet ./...
```

Tests are offline: HTTP behaviour is exercised against `httptest.Server`, and
every other case runs through saved fixtures. There are no sleeps in tests; the
retry seam is injected. `go test -short ./...` skips the 200,000-parameter scale
fixture; the full run includes it.

## Measured on this machine

Hardware: Intel Core i5-14400F, Fedora 44, Go 1.24.x.

| Run | Command | Result |
| --- | --- | --- |
| Scale correctness | `go test -run TestScaleFindsExactlyTheInjectedChange ./internal/contract` | PASS, peak RSS 227.9 MiB for 2,500 maps × 10 actions × 8 params (200,000 params) |
| Scale comparison | `go test -run=^$ -bench BenchmarkCheckScale -benchmem ./internal/contract` | 1.35 s/op identical, 1.36 s/op with one injected break; 612 MB/op, 11.18 M allocs/op |
| Quality gates | `go test -shuffle=on -count=5 ./...`, `go test -race ./...`, `go test -coverprofile=… ./...` | all packages ok, order-independent; 80.3% statement coverage |
| Live adapter | `mapguard capture --map asos.com --map ikea.com/de/de --map 1800contacts.com --protocols` | complete, 5 observations, 3 maps observed |
| Live audit | `mapguard audit --snapshot <live>` | exit 0, 0 breaking, 0 review, 1 info (OpenAPI pin) |
| Preserved vs live | same three maps, `--require-map` each | exit 0, no contract change between the preserved capture and the live re-read |

The scale figures are local-fixture numbers, not a production claim. The
preserved and live captures were taken on the same day, so the comparison
demonstrates the gate working, not a historical drift finding. The benchmark in
`internal/contract/scale_test.go` also asserts the answer: an identical
200k-parameter catalogue produces zero findings, and one injected required
parameter produces exactly the break plus the unchanged-version review.

## License

MIT. See `LICENSE`.
