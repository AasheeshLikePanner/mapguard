# MapGuard

MapGuard is a small Go tool for checking changes to AgentWeb's Action Maps.

An agent that calls an action today might send only `query`. If a new version of
that action makes `region` required, the same call fails — and you find out when
a workflow breaks, not when the metadata changed. MapGuard reads the public
metadata before and after, compares the two, and tells you what changed, why it
matters, and which of your known calls would stop working.

```json
// before
{"name": "search_products", "params": [{"name": "query", "required": true}]}

// after
{"name": "search_products",
 "params": [{"name": "query", "required": true},
            {"name": "region", "required": true}]}
```

A call sending `{query: "shoes"}` was valid and is not any more. MapGuard reports
that as a breaking change, shows the previous call shape as a witness, and — if
you give it a list of the calls your workflows actually make — tells you that
this one call breaks while another that already sends `region` does not.

I built it because AgentWeb publishes enough metadata to reason about this, and
nothing public consumed it that way. It uses public metadata only: no API key, no
browser, and it never executes a real action.

## Try it

Requires Go 1.24 or newer. Everything below runs offline from a fresh clone.

```sh
go build -o mapguard ./cmd/mapguard

# Import a real capture of AgentWeb metadata.
./mapguard capture --import testdata/captured/index.json --protocols --out snapshots/base
./mapguard audit --snapshot snapshots/base

# Compare it with a deliberately modified capture.
./mapguard capture --import testdata/synthetic/mutations/index.json --out snapshots/mutated
./mapguard check --base snapshots/base --candidate snapshots/mutated
```

The second capture is synthetic. It adds a required parameter, changes an action
from `read` to `write`, and makes an advertised outcome worse. The comparison
exits with code 1 and shows the symbolic call that would be affected.

To capture current public metadata instead:

```sh
./mapguard capture --map asos.com --map ikea.com/de/de --protocols --out snapshots/live
```

Use a new output directory for each capture. Existing snapshots are never
overwritten.

## Consumer impact

A comparison says what changed. It does not say which of your calls that change
reaches. `impact` answers the second question by projecting the comparison onto a
manifest of calls you already make.

```sh
./mapguard impact --base snapshots/base --candidate snapshots/mutated \
  --consumers workflows.json
```

```json
{
  "workflows": [
    {
      "id": "product-search",
      "calls": [
        {
          "map": "asos.com",
          "action": "search_products",
          "inputs": [
            {"name": "query", "kind": "literal", "value": "shoes"},
            {"name": "region", "kind": "dynamic"}
          ]
        }
      ]
    }
  ]
}
```

An input is one of three things, and the difference matters:

- `literal` — the value is written in the manifest.
- `dynamic` — the name is always sent, but the value is decided at call time.
  Presence is satisfied; the value cannot be checked here.
- `null` — the call passes null.

Leaving an input out means the call does not send it at all. That is a different
state from sending null, and it is the state that makes a newly required
parameter a break. Unknown fields are rejected when the manifest is read, so a
misspelled `inputs` fails loudly instead of silently meaning "sends nothing".

| Class | Meaning |
| --- | --- |
| `incompatible` | A checked change makes this call invalid, such as a new required input it does not supply. |
| `compatible` | The call satisfies the published metadata for every checked change. |
| `needs_review` | A checked change touches the call, but whether it is acceptable depends on context MapGuard cannot see. |
| `unaffected` | No checked change reaches this call. |
| `unknown` | Evidence is missing or uninterpretable. Never a pass. |

`compatible` is not a promise. It means the published metadata is satisfied for
the changes that were checked. Runtime behaviour, values resolved at call time
and merchant-side changes are not observable from public metadata, and the report
says so in its notes.

Impact is a projection of the ordinary comparison, not a second rule engine.
Every finding already carries a map key, an action, a parameter and a rule
identifier, so `impact` decides only whether a given finding reaches a given
call. There is one implementation of what counts as a breaking change.

Calls are indexed by map and by action, so a change to one action evaluates only
the calls that invoke it rather than every call in the manifest.

`impact` exits 0 when no call is incompatible, 1 when one is, and 2 when any call
is unknown or the comparison itself was inconclusive. `--strict` also treats
`needs_review` as blocking.

## How it works

```
AgentWeb metadata or saved capture
              |
           capture                raw JSON + manifest (status, time, SHA-256)
              |
      load and verify
              |
        normalize               one Contract per map
              |
   compare against baseline     findings, evidence, exit code
              |
     project onto consumers     affected calls, if a manifest is supplied
```

Map and action identities are kept exactly as published. `ikea.com/de/de` is not
the same map as `ikea.com`.

There are four finding levels:

| Level | Example |
| --- | --- |
| Breaking | Removed action, new required parameter, read-to-write change, worse advertised outcome |
| Review | Changed default, removed authentication requirement, contract change without a version bump |
| Info | New optional parameter, version bump, description change |
| Unknown | Missing data, unsupported metadata, or unconfirmed removal |

The CLI exits 0 when the check passes, 1 for a blocking finding, 2 for incomplete
evidence or operational errors, and 130 on interruption. Unknown evidence takes
precedence over a blocking finding. `--strict` also blocks review findings;
`--format json` produces a machine-readable report.

## Incremental comparison

A comparison used to normalize both snapshots and diff every map, even when one
map had changed. A profile of the 200,000-parameter workload showed the two
halves cost about the same: one in JSON decoding, the other in the diff.

MapGuard now reuses the normalization of a payload it has already validated, and
skips the diff for maps whose bytes are identical.

An entry is addressed by the normalization version, the payload digest and the
map key that was requested. All three matter:

- The digest proves the bytes are the same, so re-parsing cannot change the
  result.
- The requested key is part of the key, because the same bytes requested as a
  different map is a conflict, not a hit. It is reported as one.
- The version is part of the key, so changing how a payload is read retires every
  cached result. Bump `NormalizationVersion` when you change a rule.

Reused evidence is re-stamped with the capture and fetch time it belongs to, so a
reused map never cites another capture's id. A payload without a digest is never
assumed unchanged.

The same reasoning applies to the diff. Comparison reads contract content, never
the capture that recorded it, so byte-identical maps cannot produce a finding,
and skipping them removes work rather than a result.

Nothing about the report changes. The test suite asserts the incremental path
produces a `reflect.DeepEqual` report to the unreused path across identical,
changed, added, removed, malformed, digestless and incomplete catalogues.

### Persistent index

A cache inside one process cannot help the next one. `--index DIR` stores the
validated normalization of each payload, so a later run reads a decision instead
of decoding the same JSON again.

```sh
./mapguard check --base snapshots/base --candidate snapshots/next --index .mapguard
```

The index is derived data and is treated as such:

- Keyed on the index format version, the normalization version, the payload
  digest and the requested map key.
- Checksummed with SHA-256 and given a magic prefix. A file that is truncated,
  corrupt, or written by a different version is discarded — never repaired, never
  trusted.
- A record whose stored map key or digest disagrees with the slot it is filed
  under is dropped, so a damaged index cannot serve one map's contract as
  another's.
- Written to a temporary file and renamed into place, so an interrupted write
  leaves the previous index intact.
- Bounded to 8,192 entries.
- Not fsynced. Losing it costs a speedup, never a result.
- Skipped entirely when the two catalogues share fewer than half their map
  payloads, because an index cannot help a full turnover.

Each of those rules has a test: `TestCorruptIndexIsDiscarded`,
`TestTruncatedIndexIsDiscarded`, `TestStaleVersionIsRejected`,
`TestInterruptedWriteKeepsPreviousIndex`, `TestIndexKeyedByMapKey`,
`TestIndexIsBounded`, `TestFullChurnSkipsIndex`,
`TestDisjointCataloguesSkipIndex`, `TestWrongIdentityIndexRecordIsDropped`, and
`TestIndexEquivalence`, which asserts the indexed report is `reflect.DeepEqual`
to the reference report across a cold run and a second process reading from disk.

The encoding is gob rather than JSON. The normalized model cannot round-trip
through JSON at all: `Field[T]` has a custom `UnmarshalJSON` that its default
marshaling does not match. gob also stores this catalogue in about 10 MiB instead
of 50 MB.

## Results

All figures below are from one machine: Intel Core i5-14400F, Fedora 44, Go
1.27.1. They are local fixture measurements, not production throughput numbers.
Every one is reproducible with the commands in the next section.

The workload is 2,500 maps, 25,000 actions and 200,000 parameters. "Reference" is
the pre-optimization path: no reuse, every comparable map diffed.

### In-memory comparison

| Changed maps | Reference | Cold | Warm | Cold allocs | Warm allocs |
| --- | --- | --- | --- | --- | --- |
| 0 (identical) | 921 ms / 613 MB | 267 ms / 110 MB | 4.4 ms / 2.4 MB | 1.20 M | 10,091 |
| 1 | 915 ms | 275 ms / 111 MB | 4.2 ms / 2.5 MB | 1.20 M | 13,655 |
| 25 (1%) | — | 295 ms / 116 MB | 8.4 ms / 6.4 MB | 1.30 M | 99,038 |
| 250 (10%) | — | 339 ms / 162 MB | 43.2 ms / 42.9 MB | 2.21 M | 899,381 |
| 2,500 (all) | 959 ms / 628 MB | 929 ms / 631 MB | 400 ms / 409 MB | 11.30 M | 8.90 M |

An unchanged catalogue drops from 921 ms and 613 MB to 267 ms and 110 MB, and to
4.4 ms and 2.4 MB with a primed cache.

The remaining cold cost cannot be skipped: both snapshots must be normalized
before any digest comparison, and the base must be parsed to learn which maps
exist. Only the candidate side of an unchanged map is free.

### End-to-end CLI

Measured by running the built command in a separate process, best of three. This
includes process start, snapshot loading, SHA-256 verification, normalization,
comparison and index I/O.

| Scenario | No index | Index, 1st run | Index, warm |
| --- | --- | --- | --- |
| Identical | 593 ms\* | 199 ms | 168 ms |
| 1 map changed | 344 ms | 161 ms | 162 ms |
| 1% changed (25) | 352 ms | 172 ms | 161 ms |
| 10% changed (250) | 429 ms | 224 ms | 217 ms |
| 100% changed (2,500) | 1.083 s | 1.072 s | 1.041 s |

\*The first invocation in the process also warms the page cache, so it is
inflated relative to the rows below it.

The index is 10.52 MiB for this catalogue. The rows are a rolling catalogue: the
index is built during the identical run and reused by the rows after it, so the
1% and 10% rows were not primed with their own answers.

The 100% row is the one that must not regress. Alternating the two modes on the
same data, best of six runs each: 1.014 s without an index and 1.026 s with one.
The difference is noise, because the index is skipped entirely when the
catalogues share no payloads. `TestCLIChurnInterleaved` asserts this and fails if
the indexed path is more than 25% above the plain one.

Two conclusions worth stating plainly:

- `check` against a warm index is about 2.2x faster, not the 50 ms that a warm
  in-memory comparison might suggest. The floor is `snapshot.Load` reading and
  hashing both catalogues, which no amount of caching above it removes.
- A 50 ms end-to-end target was not met. Reaching it would mean not loading or
  verifying the candidate snapshot, which trades integrity for speed.

### Consumer impact

Analysis only, excluding snapshot loading, one changed map, synthetic catalogue
and synthetic workflows:

| Consumer calls | Sparse change | All maps changed | Allocated (sparse) | Allocs (sparse) |
| --- | --- | --- | --- | --- |
| 10,000 | 4.3 ms | 8.9 ms | 3.3 MB | 16,669 |
| 100,000 | 35.8 ms | 162 ms | 18.1 MB | 89,023 |
| 1,000,000 | 422 ms | 2.38 s | 177 MB | 460,097 |

Split into phases, it is clear where the time goes. Building the reverse index
dominates; finding and judging affected calls is nearly free:

| Shape | Calls | Build index | Look up calls | Judge calls |
| --- | --- | --- | --- | --- |
| 1 map changed | 10,000 | 3.8 ms | 2.9 µs | 0.12 ms |
| 1 map changed | 100,000 | 28.0 ms | 10.4 µs | 1.25 ms |
| 1 map changed | 1,000,000 | 257 ms | 27.4 µs | 13.3 ms |
| all maps changed | 10,000 | 6.0 ms | 495 µs | 1.35 ms |
| all maps changed | 100,000 | 125 ms | 1.70 ms | 15.3 ms |
| all maps changed | 1,000,000 | 1.80 s | 2.00 ms | 138 ms |

Lookup and judging scale with the number of affected calls: with one action
changed, judging stays at 13 ms across a million calls. Building the index does
not — every call must be read once before it can be indexed, so it is linear in
the manifest and is the largest cost here.

These phase rows are single samples on a shared machine and moved by up to 5x
between runs; the totals were stable within about 10%. Treat the totals as the
claim and the phases as a guide to where the work is.

Peak memory for a 100,000-call analysis: 17.2 MiB allocated across 89,024
allocations, with 88.7 MiB of live heap.

### Reproducing

```sh
go test -run '^$' -bench BenchmarkCheckReference -benchmem -benchtime=1x ./internal/contract
go test -run '^$' -bench BenchmarkCheckScale -benchmem -benchtime=1x ./internal/contract
go test -run '^$' -bench BenchmarkImpactPhases -benchmem -benchtime=1x ./internal/contract
go test -run TestImpactPeakMemory -v ./internal/contract
go test -run TestCLIIndexScenarios -v ./internal/contract   # end-to-end, separate process
go test -run TestCLIChurnInterleaved -v ./internal/contract # the case that must not regress
go run ./cmd/mapdemo                                        # full demonstration
```

`cmd/mapdemo` publishes a real catalogue, loads and verifies it, compares it with
a candidate it has never seen, measures both the comparison and the consumer
impact, and then shows an incomplete capture producing an inconclusive result
instead of false removals. It runs in about three seconds.

## Missing is not the same as removed

A timeout or a partial catalogue response should not report that hundreds of maps
have disappeared, and a single 404 is not enough either.

```sh
./mapguard capture --import testdata/synthetic/incomplete/index.json --out snapshots/incomplete
./mapguard check --base snapshots/base --candidate snapshots/incomplete
```

This comparison exits with 2, not 1. Only one of the five baseline maps can be
compared; the other four are reported as unknown, and none of them is reported as
removed.

Removal confirmation requires separate 404 observations. Live confirmation waits
60 seconds by default, and the comparator also rejects observations without
sufficient timestamp separation. The saved removal fixture contains two
observations 65 seconds apart.

Snapshots retain the source URL, HTTP status, timestamp and SHA-256 of the
original response, and are written to a temporary directory and renamed into
place. The loader checks the recorded file integrity. Network reads have size
limits, timeouts, bounded retries and a shared rate limit. A full catalogue scan
is opt-in and needs a map budget and deadline.

## Response replay

```sh
./mapguard replay --cases testdata/synthetic/replay/cases.json
```

The replay fixtures cover completed actions, partial results, missing
authentication, unknown errors and ambiguous outcomes. They test consumer
decisions, not AgentWeb's private execution engine. A response that says an
action is safe to retry does not itself authorize another write or payment.

## Real data

The repository includes a [read-only capture](testdata/captured/index.json) from
12 December 2026: five map details, two catalogue pages, the MCP tool manifest,
the OpenAPI 0.9.0 document and a 404 observation.

The real capture passes the audit with no breaking or review findings:

```sh
./mapguard capture --import testdata/captured/index.json --protocols --out snapshots/base
./mapguard audit --snapshot snapshots/base
```

The breaking changes in the examples above are synthetic — deliberate mutations
used as test fixtures. They are not bugs found in AgentWeb's production
execution.

While reading the public contracts I noticed two schema/documentation
inconsistencies, involving retry safety and the error-code enum. The evidence and
reproduction steps are in [UPSTREAM.md](UPSTREAM.md). They are reported as
observations about the published documentation, not as confirmed production
defects.

## Tests

```sh
go test ./...
go test -race ./...
go vet ./...
gofmt -l .
```

Tests run offline against saved fixtures and local HTTP servers, and cover
pagination, retries, cancellation, corrupted snapshots, incomplete captures,
removal confirmation, compatibility rules and index integrity. `go test -short
./...` skips the large correctness and scale tests. The three fuzz targets
(`FuzzValidateJSON`, `FuzzNormalizeDetail`, `FuzzDecodeConsumers`) are run with:

```sh
go test -run=^$ -fuzz=FuzzDecodeConsumers -fuzztime=30s ./internal/contract
```

## Limits

MapGuard can only see what AgentWeb publishes. It cannot detect a merchant
website changing behind an unchanged contract, verify a payment, or prove that an
action completed. It does not implement general JSON Schema compatibility
checking; OpenAPI is retained as a versioned input.

`NormalizationVersion` is a manual discipline. Changing a normalization rule
without incrementing it will serve stale cached results.

The code uses only the Go standard library. The main packages are `snapshot`,
`contract` and `replay`.

MIT — see LICENSE.
