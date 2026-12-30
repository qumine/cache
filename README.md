# QuMine Cache

**One checked copy of public game files for all Minecraft servers of a cluster.**

Every Minecraft server downloads its software, plugins and mods from the internet, often the same files again and again. QuMine Cache keeps one copy. The first server that needs a file has it downloaded, all others get it from the cache, and every file is checked against its checksum before anyone gets it.

- **Safe to lose.** If the cache is down, slow or full, clients that support it download from the original site.
- **No wrong files.** Each request names the checksum it expects. A file that doesn't match is never kept or handed out.
- **No open proxy.** It only reaches the sites in its table, and only public addresses.
- **You decide what it keeps.** Each source has its own switch. Those with terms you should read first are off.

It is one small program with a disk of its own. It needs no access to Kubernetes, no database and no credentials.

| I want to… | Guide |
| --- | --- |
| Install it in a cluster and let servers use it | [Install](docs/install.md) |
| Choose what it keeps, or add a site | [Sources](docs/sources.md) |
| Ask it for a file from my own program | [Requests](docs/requests.md) |
| See whether it is used, and when something is wrong | [Monitoring](docs/monitoring.md) |
| Look up a flag or a value | [Reference](docs/reference.md) |
| Check a release before I use it | [Releases](docs/releases.md) |

[Changelog](CHANGELOG.md) · [Contribute](CONTRIBUTING.md) · [Security](SECURITY.md) · [Discord](https://discord.gg/BaHJGws575)
