# syntax=docker/dockerfile:1.7
# Multi-target Dockerfile for the unified 23Step/23step repository.
#
# Targets:
#   oss (DEFAULT) — Pure GNU AGPL-3.0 self-hosted team server. Contains ZERO
#                   proprietary server/ee/ code (`go build ./cmd/api`).
#   ee            — 23step Enterprise / Cloud server (`go build -tags ee ./cmd/api`).
#                   Unlocks Enterprise SSO, Shared Team Brain, Attest governance,
#                   and commercial AI Marketplace plugins when supplied with a
#                   signed offline STEP23_LICENSE_KEY (see server/ee/LICENSE).
#
# Usage (from repository root):
#   docker build -t 23step:local .                   # pure AGPL-3.0 (default)
#   docker build --target ee -t 23step-ee:local .    # Enterprise / Cloud

FROM --platform=$BUILDPLATFORM golang:1.27-bookworm AS go-base
WORKDIR /src
COPY cli/go.mod cli/go.sum ./cli/
COPY server/go.mod server/go.sum ./server/
RUN cd cli && go mod download && cd ../server && go mod download
COPY cli ./cli
COPY server ./server
RUN mkdir -p /data

# ---------- Enterprise / Cloud builder (-tags ee) ----------
FROM go-base AS build-ee
ARG TARGETOS=linux
ARG TARGETARCH
ARG STEP23_VERSION=dev
ARG STEP23_COMMIT=unknown
ARG STEP23_BUILT_AT=""
ARG STEP23_LICENSE_PUBKEY=""
WORKDIR /src/server
RUN LDFLAGS="-s -w \
      -X github.com/23Step/23step/cli/pkg/selfupdate.Version=${STEP23_VERSION} \
      -X github.com/23Step/23step/cli/pkg/selfupdate.Commit=${STEP23_COMMIT} \
      -X github.com/23Step/23step/cli/pkg/selfupdate.BuiltAt=${STEP23_BUILT_AT}" && \
    if [ -n "${STEP23_LICENSE_PUBKEY}" ]; then \
      LDFLAGS="${LDFLAGS} -X github.com/23Step/23step/server/ee/licensing.DefaultPublicKey=${STEP23_LICENSE_PUBKEY}"; \
    fi && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -tags ee -trimpath -buildvcs=false -ldflags="${LDFLAGS}" -o /out/api ./cmd/api && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -tags ee -trimpath -buildvcs=false -ldflags="${LDFLAGS}" -o /out/migrate ./cmd/migrate && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -tags ee -trimpath -buildvcs=false -ldflags="-s -w" -o /out/e2e-provision ./cmd/e2e-provision

FROM gcr.io/distroless/static-debian12:nonroot AS ee
LABEL org.opencontainers.image.source="https://github.com/23Step/23step" \
      org.opencontainers.image.url="https://23step.com/pricing" \
      org.opencontainers.image.title="23step Enterprise Server" \
      org.opencontainers.image.description="23step Enterprise & Cloud server with visual AI agent replay, OAuth 2.1 MCP, OIDC/Auth Proxy/Microsoft Entra ID SSO, Shared Team Brain, Attest governance, AI Marketplace plugins, and Cloud Badge Relay. Requires STEP23_LICENSE_KEY for Enterprise features." \
      org.opencontainers.image.licenses="LicenseRef-23step-Enterprise"
COPY --from=build-ee /out/api /api
COPY --from=build-ee /out/migrate /migrate
COPY --from=build-ee /out/e2e-provision /e2e-provision
COPY --from=go-base --chown=65532:65532 /data /data
ENV PORT=8080 \
    STEP23_EDITION=enterprise \
    STEP23_STORAGE=local \
    STEP23_LOCAL_DIR=/data \
    STEP23_SERVE_APP=1 \
    STEP23_SERVE_MCP=1
VOLUME ["/data"]
EXPOSE 8080
USER nonroot
ENTRYPOINT ["/api"]

# ---------- Pure AGPL-3.0 OSS builder (DEFAULT target) ----------
FROM go-base AS build-oss
ARG TARGETOS=linux
ARG TARGETARCH
ARG STEP23_VERSION=oss
ARG STEP23_COMMIT=unknown
ARG STEP23_BUILT_AT=""
WORKDIR /src/server
RUN if go list -f '{{range .Deps}}{{println .}}{{end}}' ./cmd/api ./cmd/migrate | grep -q '^github.com/23Step/23step/server/ee/'; then \
      echo "ERROR: default OSS build must not import server/ee/ packages" >&2; exit 1; \
    fi && \
    LDFLAGS="-s -w \
      -X github.com/23Step/23step/cli/pkg/selfupdate.Version=${STEP23_VERSION} \
      -X github.com/23Step/23step/cli/pkg/selfupdate.Commit=${STEP23_COMMIT} \
      -X github.com/23Step/23step/cli/pkg/selfupdate.BuiltAt=${STEP23_BUILT_AT}" && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -buildvcs=false -ldflags="${LDFLAGS}" -o /out/api ./cmd/api && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -buildvcs=false -ldflags="${LDFLAGS}" -o /out/migrate ./cmd/migrate

FROM gcr.io/distroless/static-debian12:nonroot AS oss
LABEL org.opencontainers.image.source="https://github.com/23Step/23step" \
      org.opencontainers.image.url="https://open.23step.com/#self-host" \
      org.opencontainers.image.title="23step Self-Hosted Server (AGPL-3.0)" \
      org.opencontainers.image.description="Pure GNU AGPL-3.0 self-hosted 23step team server with unlimited local users, visual AI agent replay, OAuth 2.1 MCP, CodeStamp PR badges, BYOK LastLook, and Cloud Badge Relay." \
      org.opencontainers.image.licenses="AGPL-3.0-only"
COPY --from=build-oss /out/api /api
COPY --from=build-oss /out/migrate /migrate
COPY --from=go-base --chown=65532:65532 /data /data
ENV PORT=8080 \
    STEP23_EDITION=oss \
    STEP23_STORAGE=local \
    STEP23_LOCAL_DIR=/data \
    STEP23_SERVE_APP=1 \
    STEP23_SERVE_MCP=1
VOLUME ["/data"]
EXPOSE 8080
USER nonroot
ENTRYPOINT ["/api"]
