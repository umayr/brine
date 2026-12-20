# Released Dill integration tests

`TestReleasedDill` runs Brine's local Dill runner against v0.28.0, the release bundled in the Brine image. It does not start Brine or connect to a container engine. The test is opt-in: `go test ./...` skips it unless `BRINE_TEST_DILL` is set. Once enabled, missing prerequisites and a mismatched release version are errors.

## Setup

Use the Go version in `go.mod` and install [Pkl 0.31.1](https://github.com/apple/pkl/releases/tag/0.31.1), the version bundled in Brine. The test checks the Pkl executable on `PATH` or uses `DILL_PKL_PATH` if set. It passes the resolved path to Dill so the test does not use Dill's downloader or cache.

Download the matching binary and schema archive from the [Dill v0.28.0 release](https://github.com/umayr/dill/releases/tag/v0.28.0). For macOS arm64:

```sh
mkdir -p /tmp/brine-dill-test
cd /tmp/brine-dill-test
curl -fL -o dill https://github.com/umayr/dill/releases/download/v0.28.0/dill-darwin-arm64
curl -fL -o schema.zip 'https://github.com/umayr/dill/releases/download/v0.28.0/dill%400.28.0.zip'
shasum -a 256 dill schema.zip
# Compare both digests below before running Dill or extracting the schema.
chmod +x dill
./dill version  # v0.28.0
unzip -p schema.zip dill.pkl > dill.pkl
```

Use the binary and SHA-256 digest for your platform:

| Release asset | SHA-256 |
| --- | --- |
| `dill-darwin-arm64` | `bd7fd15b2d27093bcb328cbbb434bedfda47a272ac123d2eb14091279bc971f9` |
| `dill-darwin-amd64` | `12b1f8b61f7c908ede0791ccbe8c58fbee812ea50385dd74f5d552239b1b2a93` |
| `dill-linux-amd64` | `558c60b3ec7caac36e3ee5ddf9f42fb4229f0818b9d4cbfe71a89e9d22adb6fb` |
| `dill-linux-arm64` | `000d864747caa0d09687837fdc0b84a199488a3152d0d7ec27a898b3a593cfdb` |
| `dill@0.28.0.zip` | `660c3800ec9b13d23f3f2a072a3d15b33328668be4c4d88b86567bba729d9b5e` |

From the Brine checkout, run:

```sh
BRINE_TEST_DILL=/tmp/brine-dill-test/dill \
BRINE_TEST_DILL_SCHEMA=/tmp/brine-dill-test/dill.pkl \
go test -count=1 -v ./internal/dill -run '^TestReleasedDill$'
```

The test checks the reported version, not the asset digest. It imports a temporary copy of the release schema locally and does not fetch Pkl packages, pull images, or contact a live socket.

## Coverage and limits

The suite uses the same runner methods as Brine for file validation, stdin validation, and formatting. It checks explicit socket selection using a nonexistent socket, rejection when no socket is configured, private runtime HOME, relative imports, invalid Pkl and schema types, and formatting without modifying the source file. For malformed Pkl, it also checks Dill's exit code `1` and JSON `evaluator_failure` separately from the diagnostic Brine returns. It does not test plan, lifecycle operations, or the web/API layers.

## Vendored goldens

`internal/dill/testdata/dill-<version>/` holds Dill's published fixtures for the release the `Dockerfile` bundles; its README names the tag and commit. These tests run in `go test ./...` without a Dill binary.

- `preflight/` is the contract set: each `preview-*` result must decode with its reported values intact, keep its outcome, and be refused as a later contract version. Only a succeeded result is accepted as an agent deployment preview. A new fixture with no entry in the test fails by file name.
- `operation/` holds `dill.operation/1` results. Brine's decoder (`DecodeOperationResult`) is tested against every outcome and effects pair, truncation, a future version and extra fields; every other Dill output decoder must refuse these results, including successful ones.
- No vendored fixture, decoded preflight result or rendered preview may contain a `SENTINEL` secret marker.

The goldens cover preflight and operation results only. Dill publishes none for `plan`, `ps` or `validate` JSON, agent deployment status or container metrics, which Brine tests against hand-written samples.

### Refresh on a Dill bump

After changing `DILL_VERSION` in the `Dockerfile`, run:

```sh
make dill-goldens DILL=/path/to/dill
go test ./...
```

The target reads the `v<version>` tag from that checkout, replaces the vendored directory and updates the test paths. If the preflight fixtures changed, review the difference and update the frozen corpus hash and expected outcomes in the tests.
