# Glossary

Terms used in the code and reports.

| Term | Meaning |
| --- | --- |
| Map key | Exact provider key, such as `ikea.com/de/de`. Not just the hostname. |
| Action | A named operation within a map, advertised as `read` or `write`. |
| Parameter | An action input. `required: true`, `required: false` and a missing flag are distinct observations. |
| Outcome | Advertised limitation of an action (`partial` or `unavailable`). A missing outcome means no limitation was advertised, not that a live run succeeded. |
| Observation | One public response, including its raw bytes, URL, status, fetch time and digest. |
| Snapshot | Saved observations and a manifest describing the capture scope and coverage. |
| Coverage | Whether the requested metadata was observed or absence was confirmed. Incomplete coverage cannot establish a passing check. |
| Finding | A reported contract change or audit observation, with severity and supporting evidence. |
| Witness | A symbolic caller input that illustrates a compatibility break. It is not a live request. |
| Replay | Offline validation of consumer decisions against response fixtures. |
| Unknown | Evidence is missing or cannot be interpreted. No conclusive result. |
| Synthetic | A deliberately created or modified fixture, never presented as a real AgentWeb run. |
