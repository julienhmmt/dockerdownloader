# dockerdownloader v0.0.5

Fixes from a full review of the application. No new runtime dependencies.

## Behaviour changes

- **Platform check.** An image published only for another platform than the
  requested one now fails instead of being bundled under the wrong architecture.
- **`load.sh`** no longer stops at the first failed load or push: it goes through
  every image, lists the failures and exits `1`. `SKIP_PUSH=1` loads without
  pushing, which is the default when `registry_prefix` is empty
  (`SKIP_PUSH=0` forces the push).
- **Stricter startup checks**, shared by the TUI and `batch`: platform, registry
  prefix (`https://...` is refused), proxy scheme, and output dir.
- **`resume`** re-pulls a tag that moved on the registry, and keeps the cached
  image when the registry is unreachable.
- `batch` exits `1` when interrupted while bundling (was `130`).
- `dockerdownloader images.yaml` is a usage error instead of silently ignoring
  the argument. A reference without a tag (`nginx`) is accepted as `latest`.

## Security

- **Go 1.27.5 required.** Fixes GO-2026-7038, GO-2026-7049, GO-2026-7051 and
  GO-2026-7052 in `net/http` and `encoding/json`.

## Fixes

- A download that receives no data for 5 minutes is aborted and retried.
- Interrupting a bundle build no longer leaves a hidden archive in the output dir.
- After `esc` during a download, finished images are reused by the next pass.
- The error screen offers `r` to build the bundle again without downloading.
- Failures are counted live, list screens fit the terminal, and retried images
  keep their place in the list.
- Themes: every text and background uses the theme's colors (image names were
  unreadable while downloading with a light theme on a dark terminal), and
  secondary text has a contrast of at least 4.5:1.
- The footer shows the main keys only; `?` lists all of them.
- Building the bundle shows its progress; elapsed time is shown while busy.
- Failed images show a plain reason, with the full error below the list.
- `d` can be undone with `u`, and quitting warns before downloaded images that
  are not bundled yet are lost.
- A bundle with missing images is announced as partial.
- `dockerdownloader help` and `-h` list the subcommands.
- On the failures screen, `esc` goes back to the list instead of quitting and
  losing the downloaded images.
- Small terminals get a compact layout that keeps the keys visible.
- The bundle path and the next commands are printed when the TUI quits.
- Bundles are created with mode `0644` instead of `0600`.
- `verify` rejects an archive truncated in its last bytes.
- SBOM package URLs carry the resolved digest, the full repository and the tag.

## Install

```sh
go install github.com/julienhmmt/dockerdownloader@v0.0.5
```

Or download the archive for your platform below (Linux, macOS, Windows on
amd64 and arm64; `checksums.txt` covers every artifact).

## Compatibility

Bundles produced by earlier versions remain valid. Building from source requires
Go 1.27.5+.

## License

AGPL-3.0.
