# Contributing to QuMine Cache

QuMine Cache keeps one checked copy of public game files for many Minecraft servers.

## Choose a starting point

For help, [join the QuMine Discord](https://discord.gg/BaHJGws575) and start a post in **support**. Remove private addresses from logs before sharing them.

- [Report a bug](https://github.com/qumine/cache/issues/new?template=bug.yml) with a minimal example.
- [Suggest a feature or a source](https://github.com/qumine/cache/issues/new?template=feature.yml). For a source, name its site, the checksums it publishes and its terms.
- [Report a security concern privately](SECURITY.md).

Small corrections can go straight into a pull request. For changes to requests or the configuration, open an issue first to discuss compatibility.

## Set up a checkout

You need Go 1.27.5 or later, Make, Helm 3.8+ and [golangci-lint v2.16.0](https://github.com/golangci/golangci-lint/releases/tag/v2.16.0), and Docker to build images.

```sh
git clone https://github.com/qumine/cache.git
cd cache
git switch -c my-change
make all
```

`make all` runs all local checks. `make image` builds `qumine/cache:dev`, and `make release-snapshot` everything a release has, without publishing it.

## Which tests should stay?

Keep a permanent test when it catches a realistic failure that existing checks miss. These matter most:

- Nobody gets bytes that don't match, also after a crash, on a full disk or from a site that lies.
- No request reaches an address outside the sources.
- One client can't take the cache away from another.

Tests use sites on loopback and never the internet. Use `testing/synctest` for time.

## Commits and pull request titles

Use [Conventional Commits](https://www.conventionalcommits.org/en/v1.0.0/) for **every commit in a pull request** and for the **PR title**, for example `fix(store): keep files that are being read`. Use `!` before the colon for a breaking change and explain the migration.

We only squash-merge. The PR title becomes the commit subject on `main` and a line in the release notes, so it should describe the result for users.

### DCO sign-off

Read the [Developer Certificate of Origin](https://developercertificate.org/) (DCO). By signing off, you certify that you have the right to submit the contribution under the project's license. Sign off every commit you author.

```sh
git commit -s -m "docs(install): explain how to size the disk"
```

The `Signed-off-by` trailer must match your commit author name and email. Both appear in the public history. If you forgot it on your latest commit, run `git commit --amend --no-edit --signoff` before pushing. Never sign off for someone else.

## Open a pull request

Keep one change in behavior per pull request. Explain what users will notice and how you verified it. Update the affected guides and add a short entry under [Unreleased](CHANGELOG.md#unreleased). Keep private data out of examples.

Maintainers release with the [release runbook](docs/maintainers/publishing.md).
