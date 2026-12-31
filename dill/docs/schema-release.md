# Schema release

For contributors. The schema is published as `package://pkg.ushd.ca/dill@VERSION#/dill.pkl`, released with Brine's tag. Archives are assets of `github.com/umayr/brine` releases; versions up to 0.31.0 live in `github.com/umayr/dill` releases, **which must never be deleted**. Never change or replace a published version.

## What the tag workflow does

`.github/workflows/release.yml`, after publishing the image:

1. Stages only `PklProject` and the schema's modules, checks that the released programs hold the same ones, and checks the zip's contents, checksums and metadata (version, URI, archive URL, digest).
2. Compares existing release assets byte for byte, uploads missing ones, and `SHA256SUMS` over the `dill`, `brine` and `brinectl` binaries, each `<name>-<os>-<arch>` for four platforms.
3. Only then pushes the discovery metadata to `umayr/pkl-registry` (deploy key `PKL_REGISTRY_DEPLOY_KEY`, write access to that repository only).
4. Fetches the package over HTTPS and evaluates a module with an empty Pkl cache.

It fails closed on any difference, a changed asset or registry file, a race or a non-fast-forward push.

## If it fails

Re-run the same tag with identical source and toolchain: it verifies what exists and fills gaps. A rebuild that is not byte-identical fails on purpose. A wrong version needs a new version or an investigation, **never an overwrite**. Protect release assets, the registry branch and the deploy key.

Check a published version (read-only):

```sh
cd dill && PKL=/path/to/pkl python3 scripts/smoke-schema.py VERSION
```

## Versions a release reads

Each program holds the schema of its source tree and reads recipes written for `Oldest` in `dill/internal/schema/schema.go` up to its own version with it. Every version a recipe names is a two-line module that extends the schema of the package inside the program, `dill@VERSION-bundled` (`dill:helpers` amends it), so that files written for different versions have the same types. Additions need nothing. After any other change raise `Oldest` and say in the release notes what recipes have to change.

`dill init`, `dill-import` and Brine's new stacks name the program's version, as `dill:schema@VERSION`. A build after a release names that release, and one without a version names `Oldest` and refuses nothing as too new. Nothing has to be edited after a release.

## Pkl version

`internal/loader/pkl-toolchain.json` is the only source of the Pkl version and asset digests, for runtime, CI and `scripts/install-pkl.py`. Take digests from the upstream release API, update all platforms together, then run `make validate`. The digests are a checked-in trust decision, not a signature; Pkl's first-use package checksums do not authenticate the publisher either.
