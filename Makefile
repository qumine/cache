VERSION ?= $(shell git describe --tags --always --dirty)
IMAGE ?= qumine/cache:dev
IMAGE_ARCH ?= $(shell docker version --format '{{.Server.Arch}}')
HELM ?= helm
CHART := charts/cache

GORELEASER_VERSION ?= v2.20.6

.PHONY: all lint vet test build binary image chart package-chart
all: lint vet test build chart
lint:
	golangci-lint fmt --diff ./...
	golangci-lint run ./...
vet:
	go vet ./...
test:
	go test -race -count=1 -timeout=2m ./...
build:
	go build -o bin/ ./cmd/cache

binary:
	arch="$(IMAGE_ARCH)"; test -n "$$arch" || { echo "set IMAGE_ARCH: the Docker daemon's architecture is unknown" >&2; exit 1; }; \
	CGO_ENABLED=0 GOOS=linux GOARCH=$$arch go build -trimpath -ldflags="-s -w -X main.version=$(VERSION)" -o bin/linux/$$arch/cache ./cmd/cache

image: binary
	docker build -f Dockerfile --platform linux/$(IMAGE_ARCH) -t $(IMAGE) bin

# Offline Helm defaults to the Kubernetes version it was built with.
TEMPLATE = $(HELM) template test $(CHART) --kube-version 1.35.0
chart: build
	$(HELM) lint --strict $(CHART)
	@if $(HELM) template test $(CHART) --kube-version 1.34.99 >/dev/null 2>&1; then echo "chart accepted Kubernetes 1.34"; exit 1; fi
	@set -e; for bad in metrics.port=8090 metrics.port=80 logging.level=loud \
			clients.namespaceSelector.matchLabels= clients.namespaceSelector.other=x egress.dns.podSelector.matchLabels= egress.dns.port=0 egress.dns.port=65536 'egress.deny={fd00::/8}' 'egress.deny={10.0.0.1}' \
			'egress.deny={999.1.2.3/96}' 'egress.deny={1.2.3.4/33}' 'egress.deny={2001:1234::/129}' 'egress.deny={2000:::/50}' 'egress.deny={2001::1::/64}' \
			'egress.deny={2001:abc/64}' 'egress.deny={2001:1:2:3:4:5:6:7:8/64}' 'egress.deny={2001:1:2:3:4:5:6::7/64}' 'egress.deny={2001:g::/64}' 'egress.deny={2000::/3}' 'egress.deny={0.0.0.0/0}'; do \
		if $(TEMPLATE) --set "$$bad" >/dev/null 2>&1; then echo "chart accepted $$bad"; exit 1; fi; \
	done
	@set -e; for bad in 'clients.namespaceSelector={"matchLabels":{}}' 'clients.namespaceSelector={"matchExpressions":[]}' 'egress.dns.podSelector={"matchLabels":{}}' \
			'clients.podSelector={"matchLabel":{"a":"b"}}' 'clients.podSelector={"matchLabels":{}}' 'clients.podSelector=1' 'clients.namespaceSelector=false' \
			'clients.namespaceSelector={"matchLabels":{"a":"b"},"matchExpression":[]}' 'clients.namespaceSelector={"matchLabels":["a"]}' \
			'clients.namespaceSelector={"matchLabels":{"qumine.io/download-cache":null,"a":"b"}}' 'clients.podSelector={"matchLabels":{"a":true}}' \
			'clients.podSelector={"matchExpressions":[{"key":"a","operator":"in","values":["b"]}]}' 'clients.podSelector={"matchExpressions":[{"key":"a","operator":"In"}]}' \
			'clients.podSelector={"matchExpressions":[{"key":"a","operator":"Exists","values":["b"]}]}' 'clients.podSelector={"matchExpressions":[{"key":"a","operator":"In","value":["b"]}]}' \
			'clients.podSelector={"matchExpressions":[{"key":"a","operator":"In","values":[true]}]}' \
			'clients.podSelector={"matchExpressions":[{"key":"a","operator":"In","values":[7]}]}' \
			'clients.podSelector={"matchExpressions":[{"key":"a","operator":"NotIn","values":[null]}]}' \
			'clients.podSelector={"matchExpressions":[{"key":"a","operator":"In","values":[{}]}]}' \
			'clients.podSelector={"matchExpressions":[{"key":"a","operator":"In","values":"b"}]}' \
			'clients.podSelector={"matchExpressions":[{"key":"a","operator":"Exists","values":"wrong"}]}' \
			'clients.podSelector={"matchExpressions":[{"key":"a","operator":"DoesNotExist","values":{"b":1}}]}' \
			'metrics.podLabels=1' 'metrics.podLabels={"a":null}' 'metrics.namespaceLabels=["a"]'; do \
		if $(TEMPLATE) --set-json "$$bad" >/dev/null 2>&1; then echo "chart accepted $$bad"; exit 1; fi; \
	done
	@$(TEMPLATE) --set-json 'clients={"namespaceSelector":{"matchLabels":{"a":"b"},"matchExpressions":[{"key":"c","operator":"In","values":["d"]}]},"podSelector":{"matchExpressions":[{"key":"e","operator":"Exists"}]}}' >/dev/null
	@# Without a selector the default applies, and an own one replaces it.
	@$(TEMPLATE) --set clients.namespaceSelector=null | grep -q 'qumine.io/download-cache: enabled'
	@$(TEMPLATE) --set-json 'clients.namespaceSelector={"matchLabels":{"own":"a"}}' --set-json 'egress.dns={"namespaceSelector":{"matchLabels":{"own":"b"}},"podSelector":{"matchLabels":{"own":"c"}}}' \
		--set-json 'metrics={"namespaceLabels":{"own":"d"},"podLabels":{"own":"e"}}' | \
		awk '/own: [a-e]$$/ {n++} /download-cache: enabled|kube-system|kube-dns|name: monitoring|qumine.io\/scrape/ {print "default beside an own selector: " $$0; bad=1} END {exit bad || n != 5}'
	@# The program itself reads the configuration that the chart writes.
	@set -e; mkdir -p bin; for set in config=null 'config.enable={mojang},config.pools.software.size=30Gi,config.pools.software.idle=30d'; do \
		$(TEMPLATE) --set "$$set" --show-only templates/cache.yaml | \
			awk '/^  config.yaml: \|/ {on=1; next} /^---/ {on=0} on {sub(/^    /, ""); print}' > bin/config.yaml; \
		bin/cache --check --config bin/config.yaml; \
	done
	@# More ranges never replace the built-in ones.
	@$(TEMPLATE) --set 'egress.deny={203.0.113.0/24,2a00:1::/32,2a00:1:2:3:4:5:6:7/128,2001:DB8::1/128,2001::/16}' | awk '/- 10.0.0.0\/8/ {a=1} /- 203.0.113.0\/24/ {b=1} /- 2a00:1::\/32/ {c=1} END {exit !(a && b && c)}'
	@$(TEMPLATE) --set metrics.port=0 | awk '/metrics/ && !/bind-address=0/ {print; bad=1} END {exit bad}'
	$(MAKE) package-chart

package-chart:
	mkdir -p bin
	$(HELM) package $(CHART) -d bin

# What a release builds, into dist/. Nothing is pushed or published.
.PHONY: release-snapshot verify-release-files verify-snapshot
release-snapshot: chart
	GOBIN=$(CURDIR)/bin go install github.com/goreleaser/goreleaser/v2@$(GORELEASER_VERSION)
	bin/goreleaser check
	bin/goreleaser release --snapshot --clean
	$(MAKE) verify-snapshot

# GoReleaser leaves the chart where it is, so it is copied beside the checksums.
verify-release-files:
	@set -eu; version=$$(awk '/^version:/ {print $$2}' $(CHART)/Chart.yaml); \
		cp "bin/qumine-cache-$$version.tgz" dist/; release=$$(jq -er .version dist/metadata.json); \
		for file in "qumine-cache-$$version.tgz" "qumine-cache_$${release}_linux_amd64.tar.gz" "qumine-cache_$${release}_linux_arm64.tar.gz"; do \
			awk '{print $$2}' dist/checksums.txt | grep -Fx "$$file" >/dev/null; \
		done
	cd dist && shasum -a 256 -c checksums.txt

verify-snapshot: verify-release-files
	@set -eu; version=$$(jq -er .version dist/metadata.json); native=$$(docker version --format '{{.Server.Arch}}'); \
		for arch in amd64 arm64; do \
			image="ghcr.io/qumine/cache:$$version-$$arch"; \
			test "$$(docker image inspect --format '{{.Os}}/{{.Architecture}} {{.Config.User}}' "$$image")" = "linux/$$arch 65532:65532"; \
			if [ "$$arch" = "$$native" ]; then \
				test "$$(docker run --rm --pull=never --network=none --read-only --cap-drop=ALL --security-opt=no-new-privileges "$$image" --version)" = "$$version"; \
			fi; \
		done
