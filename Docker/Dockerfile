# Keep compilation native to the builder; Go cross-compiles the static
# executable for the requested Linux platform (amd64 or arm64).
FROM --platform=$BUILDPLATFORM golang:1.25.0-alpine AS builder
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.* ./
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY Docker/healthcheck/ ./Docker/healthcheck/
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-w -s" -o /out/morph-gateway ./cmd/server && \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-w -s" -o /out/healthcheck ./Docker/healthcheck
RUN mkdir -p /runtime/data /runtime/tmp && chmod 0700 /runtime/data /runtime/tmp

# No shell, package manager, or Go toolchain in the runtime image.
FROM scratch
WORKDIR /app
COPY --from=builder /out/morph-gateway /app/morph-gateway
COPY --from=builder /out/healthcheck /app/healthcheck
# Docker initializes a fresh named volume from the image directory,
# including its ownership. Existing/bind-mounted volumes need provisioning.
COPY --from=builder --chown=65532:65532 /runtime/data /data
# Keep /tmp available for hosts that select an ephemeral registry path.
COPY --from=builder --chown=65532:65532 /runtime/tmp /tmp

USER 65532:65532
EXPOSE 8080
ENV PORT=8080
ENV REGISTRY_PATH=/data/registry_store.json
HEALTHCHECK --interval=15s --timeout=3s --start-period=10s --retries=3 CMD ["/app/healthcheck"]
ENTRYPOINT ["/app/morph-gateway"]
