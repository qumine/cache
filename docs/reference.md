# Reference

## Program

| Flag | Default | Meaning |
| --- | --- | --- |
| `--listen` | `127.0.0.1:8090` | Address to answer on. Use a private network only |
| `--metrics-bind-address` | `0` | Address for Prometheus metrics, `0` for none |
| `--dir` | `/cache` | Directory for the files, which nothing else uses |
| `--config` | none | [Configuration](sources.md#configuration) that changes the built-in sources |
| `--keep-free` | `1Gi` | How much of the disk stays free |
| `--download-room` | `3Gi` | How much more of the disk is for downloads that run, which never take more. It must hold the largest `maxFile` |
| `--downloads`, `--queue` | `16`, `128` | Downloads that run at once, and that may wait |
| `--requests` | `512` | Requests answered at once, waiting ones included |
| `--client-downloads`, `--client-requests` | `4`, `32` | The same for one client address. It must be fewer downloads than run at once |
| `--bytes-per-day`, `--client-bytes-per-day` | `500Gi`, `50Gi` | The most downloaded from sites in a day (UTC), and of that for one client address. Files that turn out wrong count too |
| `--check` | | Check the configuration and exit |
| `--version` | | Print the version and exit |

`0` switches a limit off. A restart begins a new count of the bytes in a day. Clients are told apart by the address of their connection. If yours all come from one address, for example through a NAT, raise the limits for clients.

`QUMINE_LOG_LEVEL` is `debug`, `info`, `warn` or `error`, and `QUMINE_LOG_FORMAT` is `json` or `text`.

`GET /healthz` answers 204 once the files are read.

## Fixed times

| | |
| --- | --- |
| One download, with its wait | 15 minutes |
| A site that sends nothing | 30 seconds |
| Further tries during an outage of a site | After 1 and 3 seconds |
| A file that didn't match its checksum isn't downloaded again for the same request | 10 minutes |
| A file the site doesn't have | 1 minute |

## Chart

See the comments in [values.yaml](../charts/cache/values.yaml). The Pods have the labels `app.kubernetes.io/name: qumine-cache` and `app.kubernetes.io/instance: <release>`, and the Service has the name of the release and port 8090. Network rules of clients can rely on that.

Run one replica. **The disk belongs to one process.** A second one would delete the first one's unfinished files. The cache checks each file when it is first used after a start, and when its size or time changed. It doesn't notice somebody who changes a file and hides that, so give no one else access. Clients check every file anyway.
