# Dill golden fixtures

Byte-for-byte copies from Dill tag `v0.31.0`, commit `aff197601a1138ad9dc933111e9cbe26307baf32`.
Do not edit them. Refresh with `make dill-goldens DILL=<dill-checkout>`.

`manifest.json` is Dill's `testdata/golden/manifest.json`. Each set it names is a directory here, with its contract and source path.

Brine has no `dill.operation/1` decoder: `operation/` holds denial inputs, and every Dill-output decoder must refuse them.

The data is synthetic. It is not runtime output and does not qualify any target.
