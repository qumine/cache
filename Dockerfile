FROM cgr.dev/chainguard/static:latest@sha256:9616212efb30553fb3426d2ce6dc82ff0c0199b209052683a76401331b654b80
LABEL org.opencontainers.image.title="QuMine Cache" \
      org.opencontainers.image.source="https://github.com/qumine/cache" \
      org.opencontainers.image.vendor="QuMine" \
      org.opencontainers.image.authors="QuMine contributors"

# Make and GoReleaser both stage static binaries at <os>/<arch>/cache.
ARG TARGETPLATFORM
COPY --link --chmod=0555 $TARGETPLATFORM/cache /cache-server
USER 65532:65532
EXPOSE 8090
ENTRYPOINT ["/cache-server"]
CMD ["--listen=:8090"]
