# VCorp releases

How the VCorp fork (`wizd/pinky`, branch `vcorp`) publishes its builds, and how they update themselves, also where GitHub cannot be reached. Upstream's own pipeline is in [RELEASING.md](../RELEASING.md), and the updater in [updates.md](updates.md).

## Releasing

Push to `vcorp`. [vcorp-release.yml](../../.github/workflows/vcorp-release.yml) then runs the tests, builds Windows and macOS, checks the packages, publishes a GitHub release and copies it to the mirror. A push that changes only docs (`docs/`, `*.md`) releases nothing, nor does one whose last commit message has `[skip ci]`. When pushes come faster than releases, the ones waiting are released together, by the last.

A version is the release of Pinky it is built on (the newest in CHANGELOG.md) and a count: `2026.1225.4-vcorp.2`. `go run ./scripts/release vcorp-next` prints the next one (fetch the tags first). Pushing such a tag, or "Run workflow" with a version, releases that version instead. A run for one platform only makes a release that installed copies ignore.

The notes on the update card are the `feat`, `fix` and `perf` commits on the branch since the release before, so write those subjects for people.

## The mirror

Every build looks at the mirror first and falls back to GitHub when the mirror fails:

| | |
| --- | --- |
| `https://qfs.vcorp.ai/releases/ext/pinky/latest.json` | the feed, written last |
| `…/ext/pinky/<version>/` | the release's files |
| `…/ext/pinky/pinky-setup-latest-amd64.exe` | the newest Windows installer, for a first install |
| `…/ext/pinky/pinky-latest-arm64.dmg` | the newest disk image for Apple silicon |
| `…/ext/pinky/pinky-latest-amd64.dmg` | the newest disk image for Intel Macs |

These names never change, so pages can link to them; the version they hold is `version` in `latest.json`, which any site may read (CORS). VCorp's device page shows it.

It is the MinIO that serves vcorp-chrome's packages, and stays under `ext/` since that is what the service account may write. The repository needs that account's two secrets:

```sh
gh secret set QFS_S3_ACCESS_KEY --repo wizd/pinky
gh secret set QFS_S3_SECRET_KEY --repo wizd/pinky
```

Without them the release is on GitHub, and the job "Copy to the mirror" fails: set them and re-run that job. The variables `QFS_S3_ENDPOINT`, `QFS_S3_BUCKET`, `QFS_S3_PREFIX` and `QFS_S3_REGION` replace the defaults. The address is built into each Pinky, so keep the old one serving when it changes. Nothing removes old versions from the mirror (some 200 MB each).

Whoever can write there can replace what every installed Pinky runs: the installer is not signed, and its checksum comes from the same place.

## Updating

- **Windows**, installed with `pinky-setup-…exe`: Pinky updates by itself while idle, or with Update now, and goes back to the old version when the new one does not start. The portable zip downloads the installer for the person.
- **macOS**: the builds are not signed with Pinky's Developer ID, so Pinky offers the download and the person replaces the app.
- **macOS runner**: the macOS job runs on `macos-26-intel`, as GitHub is at times out of Apple silicon runners and the job, and the release with it, then fails after 15 minutes. An Intel runner builds both apps but can't run the arm64 one, which the job warns of. Set the variable `MACOS_RUNNER` to `macos-latest` to have both run.
- Builds up to `2026.1126.1-vcorp.1` do not update themselves: install a newer one by hand once.

[vcorp-update-windows.yml](../../.github/workflows/vcorp-update-windows.yml) installs, updates and rolls back VCorp versions on GitHub's Windows runner whenever the update code changes.
