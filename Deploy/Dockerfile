# syntax=docker/dockerfile:1
# Build from the repository root: docker build -f Deploy/Dockerfile .

FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY main.go ./
COPY internal ./internal
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/bridge . \
    && mkdir -p /out/data

# scratch: the static binary, CA roots for HTTPS, and a data directory owned by the runtime user.
FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build --chown=65532:65532 /out/data /data
COPY --from=build /out/bridge /bridge
USER 65532:65532
WORKDIR /data
EXPOSE 8080
VOLUME ["/data"]
# The binary probes itself because scratch has no curl.
HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 CMD ["/bridge", "-healthcheck"]
STOPSIGNAL SIGTERM
ENTRYPOINT ["/bridge"]
