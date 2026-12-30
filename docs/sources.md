# Sources

A source is a site and the files of it that the cache may keep. A request can only pick from the sources that are on. The [built-in table](../source/defaults.yaml) has these:

| Source | Files | By default |
| --- | --- | --- |
| `mojang` | Minecraft: Java Edition's server and its logging files | **Off** |
| `bedrock` | Bedrock Dedicated Server | **Off** |
| `forge` | Forge's installers | **Off** |
| `papermc` | Paper and Folia | On |
| `purpur`, `leaf`, `pumpkin` | Purpur, Leaf, Pumpkin | On |
| `fabric`, `quilt`, `neoforge` | Loaders, installers and libraries | On |
| `geyser`, `bluemap`, `lwjgl3ify` | Geyser and Floodgate, BlueMap, the launcher of lwjgl3ify | On |

## Before you switch a source on

You run the cache, so you answer for what it keeps and who gets it. The three sources that are off have terms you should read first:

- **`mojang`, `bedrock`:** the [Minecraft EULA](https://www.minecraft.net/eula) doesn't allow distributing the game's files. Check that a cache which only your own servers reach fits with it.
- **`forge`:** parts of Forge are under the LGPL. Its [licence](https://github.com/MinecraftForge/MinecraftForge/blob/HEAD/LICENSE.txt) excludes data of the Mod Coder Pack from redistribution. Check the installers you need.

The others are on because their projects publish the files under open licences. Libraries can have licences of their own. **Never make the cache reachable from the internet,** whatever it keeps.

## Configuration

The chart's `config` value, or the file of `--config`, changes the built-in table. An unknown field or name is an error, and `--check` finds it without starting the cache.

```yaml
enable: [mojang]
disable: [purpur]

# Never handed out, and deleted at the next start.
blocked:
- sha256:<64 hex digits>

pools:
  software: {size: 30Gi}

sources:
- name: example
  urls: [https://files.example.org/releases/]
  files: ["*.jar"]
  redirects: [cdn.example.org]
  digests: [sha256]
  pool: software
  maxFile: 100Mi
```

A source with the name of a built-in one replaces it.

| Field | Meaning |
| --- | --- |
| `urls` | What the addresses start with: `https`, a host and a path that ends with a slash |
| `files` | Patterns for the last part of the address, such as `*.jar`. Without any, every name is allowed |
| `redirects` | Other hosts the site may send the cache to, at any path. It may always redirect within its own hosts |
| `digests` | The checksums that requests may use: `sha1`, `sha256`, `sha512`. Use `sha1` only if the site offers nothing better |
| `sha1InPath` | A SHA-1 must be part of the address too |
| `userAgent` | For sites that only answer certain programs |
| `pool`, `maxFile` | Its share of the disk, and its largest file. Larger ones that are there already go at the next start |
| `off` | Listed, but neither downloaded nor handed out |

## Pools

A pool is a share of the disk. When it is full, its file that nobody used for longest goes, but never one that is being read. Files of one pool never push out another's. `idle`, such as `90d`, also deletes files that nobody used for that long.

**Each file counts 8 KiB more than its size. All pools together must be 4 GiB smaller than the disk:** 3 GiB for running downloads and 1 GiB that stays free. A file only takes another's place once it is downloaded and checked, so a request for a wrong file pushes nothing out. If the disk is fuller than the pools say, files go until there is room again.

| Pool | Default size | Unused files |
| --- | --- | --- |
| `software` | 14 GiB | Stay until the room is needed |
| `tools` | 2 GiB | Go after 90 days |

## Withdrawn or harmful files

Add the checksum to `blocked` and roll out the change. The cache then answers [410](requests.md#answers), and clients stop. This works for clients that ask the cache. One that can reach the site directly could still get the file there.
