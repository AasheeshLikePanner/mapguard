# MapGuard

MapGuard is a small Go tool for checking changes to AgentWeb's Action Maps.

The idea is simple. An agent might be using an action today with just a query
parameter. If a new version of that action makes `region` required, the same
call may stop working. I wanted a way to catch that change before the caller
finds out at runtime.

MapGuard saves public action metadata, compares two snapshots, and shows what
changed and why it matters. It also has an offline replay tool for testing how a
consumer handles failed and partial responses.

It uses public metadata only. No API key, browser, or live action execution.

## Try it

Requires Go 1.24 or newer. The examples below work offline from a fresh clone.

```sh
go build -o mapguard ./cmd/mapguard

# Import a real capture from AgentWeb.
./mapguard capture --import testdata/captured/index.json --protocols --out snapshots/base
./mapguard audit --snapshot snapshots/base

# Compare it with a deliberately modified capture.
./mapguard capture --import testdata/synthetic/mutations/index.json --out snapshots/mutated
./mapguard check --base snapshots/base --candidate snapshots/mutated
```

The second capture is synthetic. It adds a required parameter, changes an action
from `read` to `write`, and makes an advertised outcome worse. The comparison
exits with code 1 and includes a symbolic example of a previously valid call
that would be affected by the added parameter.

You can also capture current public metadata:

```sh
./mapguard capture --map asos.com --map ikea.com/de/de --protocols --out snapshots/live
```

Use a new output directory for each capture. Existing snapshots are not
overwritten.

## How it works

```
AgentWeb metadata / saved capture
               |
            capture
               |
       raw JSON + manifest
               |
       normalize and compare
               |
       findings + exit code
```

Map and action identities are kept exactly as published. For example,
`ikea.com/de/de` is not treated as the same map as `ikea.com`.

There are four finding levels:

| Level | Example |
| --- | --- |
| Breaking | Removed action, new required parameter, read-to-write change, worse advertised outcome |
| Review | Changed default, removed authentication requirement, contract change without a version bump |
| Info | New optional parameter, version bump, description change |
| Unknown | Missing data, unsupported metadata, or unconfirmed removal |

The CLI exits with 0 when the check passes, 1 for a blocking finding, 2 for
incomplete evidence or operational errors, and 130 on interruption. Unknown
evidence takes precedence over a blocking finding. `--strict` also blocks review
findings; `--format json` produces a machine-readable report.

## Missing is not the same as removed

This was one of the important parts of the design. A timeout or a partial
catalogue response should not report that hundreds of maps have disappeared. A
single 404 is not enough either.

```sh
./mapguard capture --import testdata/synthetic/incomplete/index.json --out snapshots/incomplete
./mapguard check --base snapshots/base --candidate snapshots/incomplete
```

This comparison exits with 2, not 1. Only one of the five baseline maps can be
compared; the missing maps are not reported as removed.

Removal confirmation requires separate 404 observations. Live confirmation waits
60 seconds by default; the comparator also rejects observations without
sufficient timestamp separation. The saved removal fixture contains two
observations 65 seconds apart.

Snapshots retain the source URL, HTTP status, timestamp and SHA-256 of the
original response. They are written to a temporary directory and renamed into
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

The real capture passed the audit with no breaking or review findings. A
same-day live recheck of three maps also found no contract change. The breaking
changes shown above are synthetic; they are not bugs found in AgentWeb's
production execution.

While reading the public contracts, I noticed two schema/documentation
inconsistencies involving retry safety and the error-code enum. The evidence and
reproduction steps are in [UPSTREAM.md](UPSTREAM.md).

## Tests and performance

```sh
go test ./...
go test -race ./...
go vet ./...
go test -run '^$' -bench BenchmarkCheckScale -benchmem ./internal/contract
```

Tests run offline with saved fixtures and local HTTP servers. They cover
pagination, retries, cancellation, corrupted snapshots, incomplete captures,
removal confirmation and compatibility rules. `go test -short ./...` skips the
large correctness test.

Local benchmark on an Intel Core i5-14400F, Fedora 44, Go 1.27.1:

| Synthetic workload | Result |
| --- | --- |
| Maps / actions / parameters | 2,500 / 25,000 / 200,000 |
| Identical snapshots | 1.04 s/op |
| One injected breaking change | 1.03 s/op |
| Allocated bytes per comparison | 612 MB/op |
| Peak RSS (separate scale correctness test) | 227.9 MiB |

The scale test checks the result too: zero findings on identical contracts, and
exactly the injected break plus an unchanged-version review on the modified
contract. These are local fixture measurements, not production throughput
numbers.

## Limits

MapGuard can only see what AgentWeb publishes. It cannot detect a merchant
website changing behind an unchanged contract, verify a payment, or prove that
an action completed. It does not implement general JSON Schema compatibility
checking; OpenAPI is retained as a versioned input.

The code uses only the Go standard library. The main packages are `snapshot`,
`contract` and `replay`.

MIT — see LICENSE.
