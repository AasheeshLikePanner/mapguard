# Glossary

**Map key** — The exact opaque provider key, e.g. `asos.com` or `ikea.com/de/de`.
Never the bare host, never a display name. Identity and filenames depend on it.

**Action** — A named call scoped to exactly one map, with a declared `kind` of
`read` or `write`.

**Parameter** — A named action input. `required` is a separate presence-tracked
field: `{"required": true}`, `{"required": false}` and no flag at all are three
different observations.

**Outcome** — The published ability of an action to finish its job: absent (no
advertised limitation), `partial` (stops short, names a `missing_step`) or
`unavailable`. It is a promise about capability, not a live receipt.

**Observation** — One raw public response plus provenance: URL, status, content
type, UTC fetch time, byte length and SHA-256.

**Snapshot** — An immutable directory of observations and a manifest declaring
scope, coverage, capture ID and engine version. Loading verifies format,
regular files, byte length and digest.

**Capture** — The act of recording observations under fixed origins, budgets
and rate limits. A capture is `complete` only when everything in scope was
observed or confirmed absent.

**Coverage** — What a capture actually established. `incomplete` means absence
and change are both unproven; it is not a partial success.

**Finding** — One rule applied to one identity, with severity, before/after
evidence (pointer, bounded JSON, digest, capture ID) and an optional witness.
IDs do not depend on timestamps or worker scheduling.

**Witness** — A symbolic old call shape showing the break, e.g.
`{query: <query>}  // omits region`. Placeholders only; it validates against the
published parameter-presence policy, never against a merchant.

**Replay** — Offline validation of a saved or synthetic response against an
explicit consumer policy. No socket, no credentials, no execution path.

**UNKNOWN** — Missing or unsupported evidence. Neither success nor a proven
regression. It always fails a required gate and never becomes a green check.

**Synthetic** — A deliberately mutated fixture derived from a documented shape.
Always labelled as such in capture provenance and report output. A known
response is not a real run.
