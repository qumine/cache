# Working on QuMine Cache

One program that answers requests for public files from its own disk, and downloads each file once from the site it belongs to.

## Where to work

| Change | Start here |
|---|---|
| What a request may ask for, the built-in sources, the configuration | `source/`, [sources](docs/sources.md) |
| How sites are reached: addresses, redirects, sizes, time limits | `upstream/` |
| Files on disk: checks, room, restarts | `store/` |
| Requests, answers, waiting for a download | `cache.go`, `fill.go`, [requests](docs/requests.md) |
| Limits for clients | `limits.go` |
| Flags, start and stop | `cmd/cache/` |
| Image, chart, network rules | `Dockerfile`, `charts/cache/` |

## Code layout

- Each package is one domain, one level below the root. Avoid `internal/`, `pkg/` and `utils/`.
- Use the standard library first. A new dependency needs a reason in the pull request.
- Tests use `testing`, tables and small hand-written fakes. An interface belongs where it is used, once something needs a second implementation.

## Invariants

- **Nobody gets bytes that don't match the checksum they asked for.** A file is readable only after the check, and is checked again when it is first used after a start or changed on disk.
- **A file is known by source, address and checksum together.** A checksum alone doesn't say that a site has the file.
- **No request can choose where the cache connects to,** beyond picking from the table. The address of the socket itself is checked, not only the name. Nothing of a request is passed on to a site.
- **The cache has no secrets and no private files.** Refuse what needs a credential.
- **A failed or full cache must answer quickly.** Clients then go on without it.
- **Requests are a contract.** Clients are updated at other times, so answers and headers only grow.
- **Sources whose terms somebody must read stay off by default.**

## Verify the change

```sh
go test -race ./store -run TestRoom
make all
```

Tests never use the internet. CI also checks the release scripts. Keep commits small and sign them off as the [contribution guide](CONTRIBUTING.md#dco-sign-off) says. Only add a contributor's `Signed-off-by` with their explicit authorization.

Regular development has no deployment. A version tag starts a rehearsal that publishes nothing. [Publishing](docs/maintainers/publishing.md) needs a separate approval.
