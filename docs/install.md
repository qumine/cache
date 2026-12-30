# Install QuMine Cache

You need Kubernetes 1.35 or later, Helm 3.8 or later, a storage class and a network plugin that enforces NetworkPolicy. Run one cache for each cluster.

## 1. Read the terms of what it may keep

The built-in [sources](sources.md) that need it are **off**: Mojang's Java server files, Bedrock Dedicated Server and Forge. Without Mojang's, every server still downloads the game itself. Before you switch one on, check that its terms allow what you do. Nobody can decide that for you.

## 2. Install the chart

```yaml
# values.yaml
storage:
  size: 20Gi
# config:
#   enable: [mojang]   # once you read the terms
```

```sh
helm upgrade --install downloads oci://ghcr.io/qumine/charts/qumine-cache \
  -n qumine-cache --create-namespace -f values.yaml --wait
kubectl label namespace games qumine.io/download-cache=enabled
```

The chart creates one Pod, a volume, a Service with the name of the release and a NetworkPolicy. Only Pods in namespaces with the label may ask the cache. A selector of your own replaces that label. It may only reach the cluster's DNS and public addresses on port 443. If your DNS Pods have other labels or listen on another port, set `egress.dns`. If your Pods, Services or nodes have public addresses, add their ranges to `egress.deny`.

## 3. Let servers use it

Give clients the address `http://downloads.qumine-cache.svc:8090`. They need a version that [supports the cache](requests.md) and a network rule that lets them reach it.

**Check it. If a server can't reach the cache, it downloads directly and nothing fails.** Start two servers of the same kind and version, one after the other, each with an empty volume. In the [metrics](monitoring.md), the counters of a source that is on must go up both times, for the second server with hits. If they don't move, look at the network rules on both sides.

## Change the configuration

Change the values and run the same command again. The Pod restarts, which takes seconds. Files of sources you switch off are deleted at the start.

To make the disk larger, raise `storage.size` if your storage class allows it, then the size of a [pool](sources.md#pools).

## Remove it

Take the address away from all clients first. Then uninstall the release, which deletes the volume too. Nothing is lost that can't be downloaded again.

```sh
helm uninstall downloads -n qumine-cache --wait
```

## Without Kubernetes

Each [release](releases.md) has the program for Linux. Give it a directory of its own and an address that only your clients reach. It speaks plain HTTP and knows no users.

```sh
cache --listen=10.0.0.5:8090 --dir=/var/lib/qumine-cache --config=/etc/qumine-cache.yaml
```
