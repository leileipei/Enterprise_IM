# syntax=docker/dockerfile:1
# Enterprise IM backend deployment image.
#
# Builds the production service binaries and the operational import tools from
# the frozen Go source. The Web client is embedded into im-api via go:embed, so
# no separate frontend build step is required. The local test identity source
# (cmd/im-local-test-idp) is test-only and is deliberately NOT shipped.
#
# Build:  docker build -f deploy/Dockerfile -t enterprise-im-backend:<tag> .
# The build stage downloads Go modules and therefore needs network access.
# Where proxy.golang.org is unreachable, override the module proxy, e.g.:
#   docker build --build-arg GOPROXY=https://goproxy.cn,direct ...

# ---- build stage -----------------------------------------------------------
FROM golang:1.27-alpine AS build

# Module proxy override; the default keeps upstream behavior.
ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=${GOPROXY}

WORKDIR /src

# Download modules first so the dependency layer is cached across source edits.
COPY go.mod go.sum ./
RUN go mod download

# Copy the rest of the source (see deploy/Dockerfile.dockerignore for exclusions).
COPY . .

# Static, trimmed binaries. CGO is disabled: pgx and the whole dependency tree
# are pure Go, so the result is portable across base images.
RUN CGO_ENABLED=0 go build -mod=readonly -trimpath -o /out/ \
    ./cmd/im-api \
    ./cmd/im-outbox-worker \
    ./cmd/im-receipt-worker \
    ./cmd/im-retention-worker \
    ./cmd/im-file-worker \
    ./cmd/im-file-cleaner \
    ./cmd/im-import-compare \
    ./cmd/im-import-preflight \
    ./cmd/im-bootstrap-admin

# ---- runtime stage ---------------------------------------------------------
FROM alpine:3.20

# ca-certificates is required for outbound HTTPS (OIDC JWKS, S3, Redis TLS).
RUN apk add --no-cache ca-certificates \
    && addgroup -S im \
    && adduser -S -G im im

COPY --from=build /out/ /usr/local/bin/

# Run as the unprivileged "im" user by default.
USER im

# No default CMD: each service selects its binary via the compose command.
# im-api is the most common entrypoint for an ad-hoc run.
CMD ["im-api"]