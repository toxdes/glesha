# Releases

Build with the [Yesb](https://github.com/toxdes/yesb) version pinned in `release.toml`:
`uvx yesb@0.3.2`. Before releasing, update `version.txt` and move `CHANGELOG.md` entries from
`Unreleased` under `## VERSION - YYYY-MM-DD`. Keep an empty `Unreleased` section.
Commit the intended release changes before building so `GIT_SHA` identifies the release revision.
After publishing assets, rebuild glesha-site to update downloads and release notes.

The release workflow compiles binaries without release secrets in the `build` job, then packages,
signs and publishes from downloaded artifacts in the protected `ci-approval` `release` job. To
reproduce the builds locally:

```sh
docker buildx build --target downloads \
    --build-arg VERSION="$(cat version.txt)" \
    --build-arg GIT_SHA="$(git rev-parse --short=8 HEAD)" \
    --output type=local,dest=artifacts .
uvx yesb@0.3.2 build
uvx yesb@0.3.2 lint
python3 -m unittest discover -s packaging -p 'test_*.py'
python3 -m unittest discover -s .github/scripts -p 'test_*.py'
```

`artifacts/` is generated from the root `Dockerfile` and ignored by Git. `yesb build` packages the
prebuilt Linux binaries and support files from `Dockerfile.package`, copies the macOS and Windows
bundles from `artifacts/`, and writes `dist/`.

## Direct downloads

Files are published under `https://packages.toxdes.com/releases/` and attached to GitHub releases:

| Platform | Archive |
| --- | --- |
| Linux x64 | `glesha_VERSION_linux_amd64.tar.gz` |
| Linux arm64 | `glesha_VERSION_linux_arm64.tar.gz` |
| macOS Intel | `glesha_VERSION_macos_amd64.tar.gz` |
| macOS Apple Silicon | `glesha_VERSION_macos_arm64.tar.gz` |
| Windows x64 | `glesha_VERSION_windows_amd64.zip` |

The website installer uses `glesha_VERSION_ARCH.tar.gz` with plain manual pages.
The standard Yesb Linux archives use compressed pages.

Every bundle includes its binary, manual pages, sample configuration, license and
installation instructions. Linux archives retain the standard `usr/bin` and `usr/share` layout.
Their instructions are in `usr/share/doc/glesha/install.txt`; licenses are in
`usr/share/licenses/glesha/LICENSE`. Installers map `usr/` into the selected prefix. macOS and
Windows bundles retain their `bin/`, `share/`, `LICENSE` and `install.txt` layout.
Build output includes individual `.sha256` files and `SHA256SUMS`; bucket uploads add `.sha256`
sidecars and GitHub releases include `SHA256SUMS`.

Artifacts published before 0.5.3 live under the legacy `glesha/releases/` prefix, and Linux archives
published through 0.5.3 use the old `glesha_VERSION_ARCH.tar.gz` names. `packaging/migrate_release_prefix.py`
copies legacy objects to `releases/` without deleting the originals, so old download links keep
working. Run it once with `--apply` only after checking the dry run:

```sh
./packaging/migrate_release_prefix.py --env /path/to/release.env
./packaging/migrate_release_prefix.py --env /path/to/release.env --apply
```

## Publish

The tag workflow `.github/workflows/release.yml` runs on pushed `v*` tags. A manual workflow
dispatch is read-only validation: it checks the tag or version candidate, builds downloads and
unsigned packages locally, and never uploads or publishes. Publication requires approval through
the `ci-approval` environment.

For a release, bump `version.txt` and `CHANGELOG.md` on main, commit, then tag and push:

```sh
git tag vVERSION
git push origin HEAD vVERSION
```

The workflow validates the tag, `version.txt` and main ancestry, builds downloads, verifies
checksums, packages and signs Linux packages, verifies `dist/SHA256SUMS`, then publishes in order:
GitHub release assets, direct downloads, APT, RPM, AUR and Homebrew. Repository signing and recipe
identities stay separate: APT, RPM, and git commit signing use their own GPG secrets, and AUR and
Homebrew use separate SSH keys.

Set these secrets in the `ci-approval` environment:

- `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_ENDPOINT_URL`, `AWS_BUCKET`
- `APT_GPG_PRIVATE_KEY`, `APT_GPG_KEY_ID`, `APT_GPG_PASSPHRASE`
- `RPM_GPG_PRIVATE_KEY`, `RPM_GPG_KEY_ID`, `RPM_GPG_PASSPHRASE`
- `GIT_GPG_PRIVATE_KEY`, `GIT_GPG_KEY_ID`, `GIT_GPG_PASSPHRASE`
- `AUR_SSH_PRIVATE_KEY`, `HOMEBREW_SSH_PRIVATE_KEY`

Use separate signing environments for local verification. Build with the RPM key and sign
APT metadata with the APT key. Keep the release workflow as the publication path.

APT and RPM retain older packages in the shared bucket. Switch to GitHub history only after
verifying the original packages against the live repository indexes and GitHub asset digests.
Test the repositories with `uvx yesb@0.3.2 --env "$APT_ENV" serve apt` and
`uvx yesb@0.3.2 --env "$RPM_ENV" serve rpm`.

Homebrew publishes the `glesha` formula to `toxdes/homebrew-tap`:

```sh
brew install toxdes/tap/glesha
```

Use `yay -S glesha` to build the latest tagged release, `glesha-bin` for the prebuilt release, or
`glesha-git` for the latest development source. The binary recipe extracts the Linux archive
directly into the package root, preserving `/usr/bin` and `/usr/share`. AUR publication needs the
AUR SSH key; recipe commits require the git signing identity.

The macOS and Windows executables are cross-compiled with cgo disabled.
Native execution tests still require those operating systems; macOS bundles are not notarized.

After publishing, rebuild and deploy the website. Its installer reads `version.txt` from main.
