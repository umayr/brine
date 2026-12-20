# syntax=docker/dockerfile:1

# --- web assets -------------------------------------------------------------
# Built on the build platform (arch-independent), then copied into the Go build.
FROM --platform=$BUILDPLATFORM node:22-bookworm-slim AS web
WORKDIR /src
COPY package.json package-lock.json ./
COPY scripts/build-icons.mjs ./scripts/build-icons.mjs
# The icon build scans templates, UI scripts and Go fragments, not just assets.
COPY internal/web ./internal/web
COPY internal/auth ./internal/auth
# Fail the image if the stylesheet lost its layer order or the component layer.
RUN npm ci && npm run build:web \
 && grep -Fq '@layer base,components,pages' internal/web/static/vendor/brine.css \
 && grep -Fq '.ui-button{' internal/web/static/vendor/brine.css \
 && grep -Fq '.ui-statebar{' internal/web/static/vendor/brine.css

# --- brine binary -----------------------------------------------------------
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
# Dill's host package links the engine libraries, which need these build tags.
ENV GOFLAGS=-tags=containers_image_openpgp,exclude_graphdriver_devicemapper,exclude_graphdriver_btrfs
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/internal/web/static ./internal/web/static
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /out/brine ./cmd/brine

# --- runtime ----------------------------------------------------------------
# Debian trixie (glibc 2.41) is required by the amd64 Dill release binaries,
# which need GLIBC_2.38.
FROM debian:trixie-slim
ARG TARGETARCH
ARG DILL_VERSION=0.29.0
ARG PKL_VERSION=0.31.1

RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates git curl \
 && rm -rf /var/lib/apt/lists/*

RUN set -eux; \
    case "$TARGETARCH" in \
      amd64) pkl_arch=amd64 ;; \
      arm64) pkl_arch=aarch64 ;; \
      *) echo "unsupported architecture: $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    curl -fsSL -o /usr/local/bin/dill \
      "https://github.com/umayr/dill/releases/download/v${DILL_VERSION}/dill-linux-${TARGETARCH}"; \
    curl -fsSL -o /usr/local/bin/pkl \
      "https://github.com/apple/pkl/releases/download/${PKL_VERSION}/pkl-linux-${pkl_arch}"; \
    chmod 0755 /usr/local/bin/dill /usr/local/bin/pkl

COPY --from=build /out/brine /usr/local/bin/brine

ENV DILL_PKL_PATH=/usr/local/bin/pkl
RUN mkdir -m 0700 /data
VOLUME ["/data"]
EXPOSE 8080

# Brine writes the address it listens on here, so the check follows --port and
# --bind rather than assuming 8080.
ENV BRINE_HEALTHCHECK_ADDRESS_FILE=/tmp/brine-listen-address
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD ["brine", "healthcheck"]

ENTRYPOINT ["brine", "--data-dir", "/data", "--engine", "docker"]
