# Released Dill integration tests

`TestReleasedDill` runs Brine's local Dill runner against v0.22.0, the release bundled in the Brine image. It does not start Brine or connect to a container engine. The test is opt-in: `go test ./...` skips it unless `BRINE_TEST_DILL` is set. Once enabled, missing prerequisites and a mismatched release version are errors.

## Setup

Use the Go version in `go.mod` and install [Pkl 0.31.1](https://github.com/apple/pkl/releases/tag/0.31.1), the version bundled in Brine. The test checks the Pkl executable on `PATH` or uses `DILL_PKL_PATH` if set. It passes the resolved path to Dill so the test does not use Dill's downloader or cache.

Download the matching binary and schema archive from the [Dill v0.22.0 release](https://github.com/umayr/dill/releases/tag/v0.22.0). For macOS arm64:

```sh
mkdir -p /tmp/brine-dill-test
cd /tmp/brine-dill-test
curl -fL -o dill https://github.com/umayr/dill/releases/download/v0.22.0/dill-darwin-arm64
curl -fL -o schema.zip 'https://github.com/umayr/dill/releases/download/v0.22.0/dill%400.22.0.zip'
shasum -a 256 dill schema.zip
# Compare both digests below before running Dill or extracting the schema.
chmod +x dill
./dill version  # v0.22.0
unzip -p schema.zip dill.pkl > dill.pkl
```

Use the binary and SHA-256 digest for your platform:

| Release asset | SHA-256 |
| --- | --- |
| `dill-darwin-arm64` | `e55b35cc79d79498df4f8c4fc0e4a57a3a37276738f7ed8a6e97e0d6a867d1c0` |
| `dill-darwin-amd64` | `f54fc12626e780f2e1960e6e18eeb507d2078226841784d408cb317609dcf3d3` |
| `dill-linux-amd64` | `0f1cf09b6b1f8601a386af76d3df223a13660a05bc6aa8e6d35e2afe2e64e264` |
| `dill-linux-arm64` | `2e597817cdf64aa1de0546423d0faa6c0dc3b27c498ca1c2605a8d8360d9c0d2` |
| `dill@0.22.0.zip` | `e0b7d1886ca1a35dae8f0a70b257f2267051d089975b8a6fd5be9c2b93b58c4b` |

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
- `operation/` is denial input only. Brine has no `dill.operation/1` decoder, so its Dill output decoders must refuse every result, including successful ones.
- No vendored fixture, decoded preflight result or rendered preview may contain a `SENTINEL` secret marker.

The goldens cover preflight only. Dill publishes none for `plan`, `ps` or `validate` JSON, agent deployment status, broker replies or container metrics, which Brine tests against hand-written samples.

### Refresh on a Dill bump

After changing `DILL_VERSION` in the `Dockerfile`, run:

```sh
make dill-goldens DILL=/path/to/dill
go test ./...
```

The target reads the `v<version>` tag from that checkout, replaces the vendored directory and updates the test paths. If the preflight fixtures changed, review the difference and update the frozen corpus hash and expected outcomes in the tests.
