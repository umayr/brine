# Current-schema validation compatibility

This describes the checked-in `dill.pkl`, not the roadmap's future schema or a versioned operation protocol. `validate`, `plan`, `diff`, and `up` use evaluated configuration and offline runtime/graph validation before target access. Validation rejects unknown properties and duplicate JSON keys, invalid dependency graphs, reserved labels, malformed ports/mounts/resources and the checked healthcheck values. Modules emitting custom JSON are also checked for required services/image/probe values and engine, restart and pull-policy values. Evaluator process failures remain operational/evaluator failures, not inferred invalid input.

A `TmpfsMount` has no source, `volume` or `readOnly`.

`networkMode` accepts only `"bridge"`, `"host"` and `"none"`; `container:` and named-network values are not accepted (use `networkOwner` and `networks`). Managed namespace reference resolution and implicit dependency edges are explicitly deferred to #9. Offline validation is not a host safety policy or target capability check.

Invalid decoded input exits 2; operational/evaluator failures exit 1. Plan uses exit 1 for drift; diff returns 0 for drift; doctor returns 1 when checks fail. Structured output distinguishes evaluated invalid input and evaluator failure where command JSON rendering has started. Early global/command flag parsing, unsupported formats, and some pre-render failures do not promise JSON stdout; exit 1 alone does not distinguish drift from operational failure without the command/result context. No stable versioned machine protocol is claimed (#19).

For the current schema, decoded JSON checks nonnullable fields and collection elements, required nested targets/probe/duration components, and scalar types before Go zero values can hide nulls. Optional fields may be null, and custom JSON may omit defaulted fields for compatibility. Pkl schema evaluation remains authoritative when amending `dill.pkl`; this is not a guarantee of arbitrary JSON-producing module or future-schema parity. Engine-specific names, capabilities and target state require later checks (#15, #40).
