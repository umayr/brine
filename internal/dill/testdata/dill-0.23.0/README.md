# Dill golden fixtures

Byte-for-byte copies from Dill tag `v0.23.0`, commit `95b3aec88dca1279bd81d1f8b8d126bda5fb4789`.
Do not edit them. Refresh with `make dill-goldens DILL=<dill-checkout>`.

`manifest.json` is Dill's `testdata/golden/manifest.json`. Each set it names is a directory here, with its contract and source path.

Brine has no `dill.operation/1` decoder: `operation/` holds denial inputs, and every Dill-output decoder must refuse them.

The data is synthetic. It is not runtime output and does not qualify any target.
