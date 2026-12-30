# Releasing QuMine Cache

Pushing an SSH-signed tag of the form `vMAJOR.MINOR.PATCH` starts a rehearsal in the [release workflow](../../.github/workflows/release.yml), which publishes nothing. To publish, run the workflow again on that tag with the reviewed commit.

## Prepare a version

1. Pick an unused version. Before 1.0, a breaking change or a feature raises the minor version, a fix the patch version. Set `version` and `appVersion` in [Chart.yaml](../../charts/cache/Chart.yaml), without the `v` and with `appVersion` in quotes.
2. Move the [Unreleased](../../CHANGELOG.md#unreleased) entries under a dated version heading.
3. Run `make all` and `make release-snapshot`, which needs Docker, Buildx, jq and shasum.
4. Merge into `main` and wait for its checks.

GoReleaser builds the release notes from the [squash titles](../../CONTRIBUTING.md#commits-and-pull-request-titles) since the previous tag.

## Trusted signers

The repository variable `RELEASE_SIGNERS` holds one OpenSSH allowed-signers entry per line, such as `maintainer namespaces="git" ssh-ed25519 PUBLIC_KEY_BASE64`. Confirm a key's fingerprint independently before you add it. An empty list blocks releases.

## Publish

```sh
(
  set -eu
  version=$(awk '$1 == "version:" {print $2}' charts/cache/Chart.yaml)
  signers=$(mktemp)
  gh variable get RELEASE_SIGNERS -R qumine/cache > "$signers"
  git -c gpg.format=ssh tag -s "v$version" -m "QuMine Cache $version"
  git -c gpg.ssh.allowedSignersFile="$signers" verify-tag "v$version"
  git push origin "refs/tags/v$version"
)
```

Wait for the rehearsal, compare its full commit with your reviewed checkout, then approve it:

```sh
version=$(awk '$1 == "version:" {print $2}' charts/cache/Chart.yaml)
gh workflow run release.yml -R qumine/cache --ref "v$version" -f approved_commit="$(git rev-parse HEAD)"
```

The workflow repeats all checks, builds the image for both platforms, attests it with the chart and the archives through GitHub, checks what the registry serves, and only then publishes the draft. Published versions are never changed. A correction needs a new one.

If it stops half-way, look at the draft and the registry first. Run it again on the same tag with the same commit: it goes on from a complete draft, and refuses an incomplete or changed one.
