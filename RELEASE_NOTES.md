# dockerdownloader v0.0.4

Maintenance release from a full code audit: safer bundle output, correct proxy
handling, and a few correctness fixes. No new runtime dependencies.

## Security

- **Go 1.27.4 required.** Fixes GO-2026-6859 in `net/http`, which `govulncheck`
  reports for 1.27.3. Building from source needs Go 1.27.4+.
- **Archive checksum sidecar.** Every bundle now gets `<bundle>.sha256` beside
  it (`sha256sum -c` format). `verify` checks it first when present, so an
  archive whose contents and inner `sha256sums.txt` were rewritten together no
  longer passes. Deliver the sidecar over a separate channel for the full
  benefit.

## Fixes

- **Partial bundles no longer overwrite complete ones.** When some images
  failed (`batch` exit `3`, or `c` in the TUI), the archive is named
  `<name>-partial-bundle.tar.<ext>`.
- **Proxy environment.** The tool no longer copies `HTTP_PROXY` into its own
  config. With no `https_proxy` set, pulls use Go's standard handling, so
  `HTTPS_PROXY` wins and `NO_PROXY` is honoured. An explicit `https_proxy` /
  `-proxy` still applies to every registry.
- **Bundle disk check.** `min_free_disk_mb` is also checked on the output dir
  before the bundle is built, so a full disk fails early instead of after the
  compress step.
- **SBOM.** `sbom.spdx.json` now uses `NOASSERTION` for `downloadLocation` and
  a sanitized document namespace, so strict SPDX validators accept it.
- **Docker Hub spellings.** `nginx:1.27`, `docker.io/nginx:1.27` and
  `index.docker.io/library/nginx:1.27` are one image: deduplicated and retagged
  identically. Destinations for `index.docker.io` and `registry-1.docker.io`
  sources change to `docker.io/...`.

## Internal

- `imagelist.SplitRef` is exported and shared with the SBOM code.

## Install

```sh
go install github.com/julienhmmt/dockerdownloader@v0.0.4
```

Or download the archive for your platform below (Linux, macOS, Windows on
amd64 and arm64; `checksums.txt` covers every artifact).

## Compatibility

Bundles produced by v0.0.3 remain valid and verify without a sidecar. Building
from source requires Go 1.27.4+.

## License

AGPL-3.0.
