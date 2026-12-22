# Legacy resource audit (dill#8)

This describes the current `dill.pkl` Service fields, not the experimental Application/Deployment runtime. `docs/design/examples/` is a Pkl authoring prototype only. Merge is gated on the capability/parity contract in #15; the wire-level tests here are not evidence of cgroup enforcement.

| Field | Normalization and hash | Create / inspect | Plan |
|---|---|---|---|
| `memLimit`, `memReservation` | Pkl `DataSize`, rendered as integer bytes. `memLimit` >= 6 MiB; `memReservation` > 0 and <= `memLimit`. | Docker HostConfig memory / reservation; Podman OCI memory limit / reservation; both read HostConfig. | Compare requested bytes; removing a managed limit relies on the configuration hash. |
| `cpus` | Pkl number >= 0.01, converted through its shortest decimal form to nanocpus and floored to a 10,000-nanocpu quantum (100,000µs period). | Docker NanoCPUs; Podman quota and period; both read NanoCpus. | Compare normalized nanocpus. |
| `cpuShares` | Integer 2 to 262144. | Docker CPUShares; Podman OCI shares; both read HostConfig. | Compare requested shares. |
| `pidsLimit` | Integer: -1 (unlimited) or positive. | Docker PidsLimit; Podman OCI pids; both read HostConfig. | Nonzero compared; -1 matches live zero or -1. |
| `cpuset` | List of CPU numbers and `CpuRange` values, canonicalized to a sorted merged string such as `0,2-5` in the hash. | Docker CpusetCpus; Podman OCI CPU cpus; both read HostConfig. | Canonical comparison with the live value, including removal. |

Pkl rejects out-of-range values at evaluation; `config.ValidateRuntime` repeats the same checks for configurations that bypass Pkl. Equivalent CPU quotas share a hash after rounding to the 0.00001-core quantum. Capability, device and cpuset fields follow the same rule; `devices` and `capAdd` are hashed normalized (container path and permissions defaulted, entries sorted).

## Remaining gaps and sequencing

- The #15 foundation exposes static adapter capability discovery and preflight, not resource or host/cgroup capability checks. Resource support ranges and target-aware pre-mutation rejection remain open, including rootless/cgroup-controller availability, CPU quota minima, shares ranges, cpuset validity/availability, memory minimum and reservation relationships, PID handling and engine-specific unsupported behavior. Today validation does not prove these requests enforceable; engines may reject them after other mutations or behave differently. Existing acceptance of legacy values is not a parity guarantee.
- Podman and Docker inspect representations, unlimited/default values, cgroup v1/v2 enforcement and drift must be verified on real supported versions. Wire fixtures alone do not establish parity. #18 owns the shared conformance fixtures. #29/#32 and #40 own complete pre-mutation validation and target-aware preflight.
- Target CPU availability is not checked. Hash versioning/migration is tracked by #16 and resource removal without a trusted prior hash and effective-state observation need a defined policy.

## Isolated test observations

On an isolated Lima Ubuntu 26.04 VM with Podman 5.7, rootless container
removal failed with `rootless netns: kill network process: permission denied`.
The same resource test failed on unchanged main; the VM's AppArmor audit log
showed the `pasta` profile denying a signal from `podman` at that time. The
Lima helper uses a moving Ubuntu image and distribution packages. Use an image
and package combination with a corrected policy; do not disable AppArmor to
make the suite pass. GitHub's separate Podman integration passed. This local
observation is not a claim about every Podman or Ubuntu installation.

The opt-in `DILL_TEST_CGROUP_CPU=1` extension to `TestDillResourceLimits`
checks the cgroup-v2 quota and an increase in throttling events during a bounded
CPU workload. Run it only against an isolated disposable engine. It requires a
private cgroup namespace and readable CPU controller files and fails if that
evidence is absent. It does not establish memory, PID, reservation, CPU shares,
cpuset, cgroup-v1, or host-wide enforcement.
