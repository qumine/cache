# Verify QuMine Cache releases

The [latest release](https://github.com/qumine/cache/releases/latest) includes an image for Linux amd64 and arm64, the Helm chart and the program for both.

You need a current GitHub CLI, shasum and an empty directory. The commands stop at the first failure and only print `verified` if everything is right.

```sh
(
  set -eu
  repo=qumine/cache
  tag=$(gh release view -R "$repo" --json tagName --jq .tagName)
  version=${tag#v}
  verify() {
    gh attestation verify "$1" -R "$repo" \
      --signer-workflow "$repo/.github/workflows/release.yml" --source-ref "refs/tags/$tag"
  }
  gh release download "$tag" -R "$repo"
  verify checksums.txt
  shasum -a 256 -c checksums.txt
  verify digests.txt
  verify "qumine-cache-$version.tgz"
  verify "oci://ghcr.io/qumine/cache:$version"
  verify "oci://ghcr.io/qumine/charts/qumine-cache:$version"
  echo verified
)
```

Each file must come from this repository, its release workflow and that exact tag. If you pin by digest, verify the same `@sha256:…` reference you deploy.
