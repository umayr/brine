# Proposal: on-demand container memory over the HTTPS monitor session

Status: **draft contract**, not a supported endpoint. Tracks [Dill #150](https://github.com/umayr/dill/issues/150) and the live acquisition prerequisite of [Brine #185](https://github.com/umayr/brine/issues/185).

## Boundary

- Reuse the existing private HTTPS monitor bearer, certificate pin, signed session, binding generation and agent epoch. Use the same managed-container scope as remote inventory and inspect. Deployment credentials, Unix forwarding and other engines do not gain this route. Do not change the pairing bundle.
- A single explicit request reads one full immutable container ID on Linux Docker through the enrolled Unix socket. No inventory scan, historical data, host measurements, CPU, caches, collection timer or writes. Do not report configured memory limits as usage. The separate Prometheus transport retains its own listener and credentials and is not used here.
- Advertise `container-memory-v1` in the existing `dill.agent.capabilities.v1` monitor array only when the route and a qualified backend are configured. Discovery is authenticated configuration metadata, not a promise the engine is reachable. Consumers use the capability on the same pinned agent; absence or old-agent `404` means unsupported, not zero, and never triggers another transport or credential.

## Wire contract

`POST /v1/container-memory`, JSON with exactly one key, `containerId` (64 lowercase hexadecimal characters). No query or encoded path aliases. Use the read protocol's single `X-Request-Id`, `X-Brine-Binding` and `X-Agent-Epoch` headers and TLS monitor authorization. Apply the existing strict JSON/envelope and `Cache-Control: no-store` rules. Maximum request body: 128 bytes; maximum response: 1 KiB including envelope.

Synthetic successful data inside the existing `brine.agent.read/1` envelope:

```json
{
  "containerId": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
  "observedAt": "2026-12-07T00:00:00Z",
  "memoryUsageBytes": 0
}
```

`observedAt` is the Docker stats `read` timestamp, normalized to UTC RFC3339Nano, not the agent request time. `memoryUsageBytes` is Docker's raw `memory_stats.usage`, unsigned integer bytes (includes cache if Docker reports it). An explicit zero is a valid reading, but an absent, null, invalid or unsafe-to-display integer is not zero. Docker v25 and v28 encode `usage` with `omitempty`; when Docker omits the field the agent cannot distinguish zero from missing and reports unavailable. Do not infer process RSS, working set, application health or readiness. Brine must validate the exact ID, timestamp and value before showing the sample, and distinguish unsupported, unavailable and stale. Do not use the client wall clock alone to infer delivery freshness: validate source time on the agent and track elapsed time since receipt in the browser.

## Acquisition and failure

One in-flight acquisition per agent without a queue; a busy response carries `429` / `BUSY`. Use one shared acquisition deadline of 3.5 seconds. Docker's `stream=0` waits for two collector ticks (approximately one second each) and includes the independently stamped ID. The `one-shot=1` fast path can omit the ID on successful replies in Docker v25 and v28, so it is not used. No implicit retry, no follow or stream. At most three sequential native requests: daemon identity, exact-ID ownership inspect, and one non-streaming stats request. All must use the same verified local connection; if it closes or a stage cannot prove its binding, fail rather than redial for the remainder of the acquisition. Cap total upstream body bytes at 2 MiB and require complete, strictly parsed responses. Return generic failures only; never return daemon responses, labels, env, paths, mounts or IDs other than the requested verified container ID. Inspect is used solely for scope and immutable identity; verify the independent ID in the stats reply. Return a sample only if its engine timestamp is at most five seconds old and at most one second in the future relative to agent time at completion. Release/close the native connection even on cancellation or overload; no goroutine may retain it after admission is released.

| Outcome | Response |
| --- | --- |
| Bad shape, duplicate or extra field, invalid ID | `400 INVALID_REQUEST` |
| Missing/invalid HTTPS credential or wrong role | Existing `401` / `403`; no acquisition |
| Epoch or binding rejected | Existing read protocol error; no acquisition |
| Verified daemon does not match enrolled daemon | `409 BINDING_CHANGED`; no stats request |
| Absent, unmanaged, or no longer eligible container | `404 NOT_FOUND` for all three |
| Unconfigured or unsupported backend | No capability; `501 UNSUPPORTED` if routed to a known unconfigured handler |
| Acquisition already in progress | `429 BUSY` without queue or retry |
| Timeout, incomplete body, identity mismatch after inspect, missing/invalid reading or stale engine timestamp | `503 ENGINE_UNAVAILABLE` without a value |
| Request or upstream limit exceeded | `413 LIMIT_EXCEEDED` without partial data |

## Evidence required before enabling

- HTTPS dispatch matrix: monitor only, deploy and unauthenticated denial, capability absent without backend, no alias paths, stale epoch/generation denial, no work on rejection.
- Synthetic Unix HTTP server: exact three GETs, correct Docker non-stream semantics, no scan or writes, connection replacement refused, managed scope and identity verified twice, bounded time and bytes, concurrent overload, cancellation cleanup. Explicit samples for zero, absent/null, stale, future and malformed data.
- Packaged Linux Docker agent plus Brine browser: signed-in selected container shows exact raw bytes when available; pause polling when not visible; unsupported old pinned agent, busy, stopped target and outage are not zeros. No persistence, no fallback, and no deployment side effects. Record exact pinned pair and inspect request/response shape; do not advertise unverified engine versions. Podman is unsupported for this proposal.
