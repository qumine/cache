# QuMine Cache changelog

Changes are grouped by release, newest first. Upgrade notes call out steps for existing installations.

## Unreleased

## 0.1.0 · 2026-12-30

### Added

- The first version. It succeeds the runtime mirror of [QuMine Server](https://github.com/qumine/server), which only knew the files of its own release.
- Requests name the checksum they expect, so the cache serves every version of its sources without knowing them.
- A table of sources with a switch for each, shares of the disk, and files that are never handed out.
- Limits for each client and for all together, so that no client can take the cache away from others.

### Upgrade notes

- The files of a runtime mirror can't be taken over. Install the cache beside it, and move clients one after another.
- Clients must send `X-Expected-Digest`. Versions of QuMine Server that don't know the cache keep using the runtime mirror or the original sites.
