# QuMine Cache chart

One checked copy of public game files for all Minecraft servers of a cluster. See [the guide](https://github.com/qumine/cache/blob/main/docs/install.md) and the comments in [values.yaml](values.yaml).

```sh
helm upgrade --install downloads oci://ghcr.io/qumine/charts/qumine-cache \
  -n qumine-cache --create-namespace --wait
```
