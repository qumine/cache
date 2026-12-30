# Verify QuMine Cache releases

The [latest release](https://github.com/qumine/cache/releases/latest) includes an image for Linux amd64 and arm64, the Helm chart and the program for both.

You need a current GitHub CLI, shasum and an empty directory. Stop at the first error.

```sh
repo=qumine/cache
tag=$(gh release view -R "$repo" --json tagName --jq .tagName)
version=${tag#v}
gh release download "$tag" -R "$repo"
shasum -a 256 -c checksums.txt
for file in checksums.txt digests.txt "qumine-cache-$version.tgz" \
  "oci://ghcr.io/qumine/cache:$version" "oci://ghcr.io/qumine/charts/qumine-cache:$version"; do
  gh attestation verify "$file" -R "$repo" \
    --signer-workflow "$repo/.github/workflows/release.yml" --source-ref "refs/tags/$tag" || break
done
```

Each file must come from this repository, its release workflow and that exact tag. If you pin by digest, verify the same `@sha256:…` reference you deploy.
