# Dill golden fixtures

Byte-for-byte copies from Dill tag `v0.22.0`, commit `972ffa11ca768e6b9935140da2346e4498122c04`.
Do not edit them. Refresh with `make dill-goldens DILL=<dill-checkout>`.

- `preflight/` (`internal/preflight/testdata`): the contract set. Brine decodes the `preview-*` results with its `dill.preflight/1` decoder.
- `operation/` (`internal/operation/testdata`): denial inputs only. Brine has no `dill.operation/1` decoder, and every Dill-output decoder must refuse these.

The data is synthetic. It is not runtime output and does not qualify any target.
