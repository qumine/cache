# Monitoring

The Pod serves Prometheus metrics at `GET /metrics` on its port `metrics` (TCP 9090). The Service doesn't publish it. The chart lets Pods with the label `qumine.io/scrape=true` in the namespace `monitoring` in. Change that with `metrics.namespaceLabels` and `metrics.podLabels`.

All names start with `qumine_cache_`. Labels hold only names of the configuration and fixed words, never an address or a client.

| Metric | Meaning |
| --- | --- |
| `requests_total{source,result}` | Requests by result: `hit`, `miss` or the [reason](requests.md#answers) why there was no file |
| `sent_bytes_total{source}` | Bytes sent to clients |
| `fetched_bytes_total{source}` | Bytes downloaded from sites, also of files that weren't kept |
| `fetches_total{source,result}` | Tries to download a file |
| `mismatches_total{source,confirmed}` | Files that didn't match the expected checksum |
| `evictions_total{pool,reason}` | Deleted files: `room`, `idle`, `damaged` or `replaced` |
| `evictions_recently_used_total{pool}` | Files deleted for room within three days of their last use |
| `pool_used_bytes{pool}`, `pool_size_bytes{pool}`, `pool_files{pool}` | What a pool holds |

## What to watch

```yaml
groups:
- name: qumine-cache
  rules:
  # A site delivers wrong files. The cache doesn't keep them.
  - alert: QuMineCacheWrongFile
    expr: sum by (source) (increase(qumine_cache_mismatches_total{confirmed="true"}[1h])) > 0
  # More than half of the tries fail.
  - alert: QuMineCacheSiteFails
    expr: |
      sum by (source) (increase(qumine_cache_fetches_total{result="unavailable"}[15m]))
        > 0.5 * sum by (source) (increase(qumine_cache_fetches_total[15m])) > 0
    for: 15m
  # Clients are sent away.
  - alert: QuMineCacheBusy
    expr: sum(increase(qumine_cache_requests_total{result=~"busy|no-room"}[30m])) > 20
  # Files go that somebody still uses.
  - alert: QuMineCachePoolTooSmall
    expr: sum by (pool) (increase(qumine_cache_evictions_recently_used_total[1d])) > 10
```

**`confirmed`:** a checksum that doesn't match can be the request's fault. It counts as confirmed if the address itself contains the checksum, or if three clients expect the same one.

**How much it saves:** compare what clients got with what was downloaded.

```promql
sum(increase(qumine_cache_sent_bytes_total[7d])) - sum(increase(qumine_cache_fetched_bytes_total[7d]))
```
