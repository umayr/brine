# Draft: manual container metrics over the HTTPS monitor session

This additive contract is not shipped. Keep `container-memory-v1` and its response unchanged. Extending that response would break strict existing clients; a separate collector would duplicate target qualification and admission. Use a new capability with the existing native acquisition instead. No changes to the separate Prometheus transport.

## Wire and authority

Advertise `container-metrics-v1` in authenticated monitor capabilities only when backed by enrolled native Linux Docker. `POST /v1/container-metrics` uses the same signed session, TLS monitor scope, full immutable container ID, correlated `brine.agent.read/1` envelope, no-store policy and strict 128-byte request shape (`{"containerId":"<64 lowercase hex>"}`) as memory. No path aliases, query, new credentials, deploy or Unix-protocol fallback. Maximum response: 1 KiB including envelope. Capability absence means the richer sample is unsupported; an older agent's separately supported memory feature remains usable.

Success data has exactly these six keys; numeric readings are independently nullable:

```json
{
  "containerId": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
  "observedAt": "2026-12-07T00:00:00Z",
  "cpuBasisPoints": 12500,
  "memoryUsageBytes": "18446744073709551615",
  "networkRxBytes": null,
  "networkTxBytes": "0"
}
```

- CPU is an integer, rounded down: `10000 × online cores × container CPU delta / system CPU delta`. 10,000 represents one full logical core. Require positive `online_cpus`, paired present totals, nondecreasing container totals, positive system delta, and container delta no larger than system delta. Use checked arithmetic; values outside the JavaScript safe-integer range are unavailable. A valid zero container delta is measured zero. Do not derive CPU by subtracting separate requests.
- Memory is raw `memory_stats.usage`, not RSS or working set. Missing, null or invalid is unavailable; explicit zero is measured zero.
- RX and TX are independent sums of Docker's cumulative interface byte counters, not rates. Require a nonempty set of at most 64 distinct interface entries; if any entry lacks valid evidence for a direction, or its sum overflows uint64, that direction is unavailable. Empty, malformed, duplicate or oversized interface sets yield null for both directions. No interface names leave the agent. Do not compare with previous samples.
- Byte readings are canonical base-10 unsigned uint64 strings (no leading zero except `"0"`, signs, exponents or decimals). Invalid upstream metric fields never become zero. Structural failures that prevent verifying the sample's identity or time fail the request. An identity- and time-verified observation may have all four readings null; the UI must not present that as measured data.

## Shared acquisition and acceptance

Both endpoints share one in-flight slot per agent, without a queue, returning `429 BUSY` on contention. Reuse exactly one `/info`, one full-ID managed-container inspect, and one `stats?stream=0` in sequence on the same enrolled Unix connection, with no redial, scan, retry or write. Total acquisition budget is 3.5 seconds and 2 MiB upstream; preserve generic refusals for daemon mismatch, absent or unmanaged container, excess size and unavailable transport. The independent stats ID must match exactly. Normalize Docker `read` to UTC; require it no more than five seconds old or one second ahead at acquisition completion. Return no native diagnostics. The memory endpoint does not depend on CPU/network parsing or availability.

Qualify arithmetic, missing/zero/reset/overflow/oversized cases with synthetic native evidence; prove unchanged memory behavior, shared cross-route overload, credential/scope/epoch denials and exactly one bounded acquisition. Then verify an exact source-built Dill plus packaged Brine against disposable real Docker and Chromium: a CPU/network workload, raw counters and observation time, older-agent behavior, outage without invented zeros, and no engine writes from sampling. Only a manual request may sample. No polling, storage, cache, release or pin change follows from this draft.
