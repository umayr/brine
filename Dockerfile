# syntax=docker/dockerfile:1

# Base images are pinned by digest. `docker buildx imagetools inspect <image:tag>`
# gives today's; take it before a release, for the base's security fixes.

# --- web assets -------------------------------------------------------------
# Built on the build platform (arch-independent), then copied into the Go build.
FROM --platform=$BUILDPLATFORM node:22-bookworm-slim@sha256:c88745c2d38bc82ba20d2bdfdb18423b1d2b8968dbcfc6dbae140044ed14b31e AS web
WORKDIR /src
COPY package.json package-lock.json ./
COPY scripts/build-icons.mjs ./scripts/build-icons.mjs
# The icon build scans templates, UI scripts and Go fragments, not just assets.
COPY internal/web ./internal/web
COPY internal/auth ./internal/auth
COPY internal/catalog/apps ./internal/catalog/apps
COPY internal/recipes/files ./internal/recipes/files
COPY internal/editorschema/schema.json ./internal/editorschema/schema.json
# Fail the image if the stylesheet lost its layer order or the component layer.
RUN npm ci && npm run build:web \
 && grep -Fq '@layer base,components,pages' internal/web/static/vendor/brine.css \
 && grep -Fq '.ui-button{' internal/web/static/vendor/brine.css

# --- brine and dill ---------------------------------------------------------
FROM --platform=$BUILDPLATFORM golang:1.26-alpine@sha256:4d2cf55d41880773be5cf6ad35fbdd53d3555d44e476a7892594482eac973bbe AS build
# Dill links the engine libraries, which need these build tags.
ENV GOFLAGS=-tags=containers_image_openpgp,exclude_graphdriver_devicemapper,exclude_graphdriver_btrfs
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/internal/web/static ./internal/web/static
# The helpers that set secret variables, built as `make helper` builds them.
RUN for arch in amd64 arm64; do \
      CGO_ENABLED=0 GOOS=linux GOARCH=$arch GOFLAGS= go build -trimpath -buildvcs=false -ldflags "-s -w -buildid=" \
        -o dill/internal/envhelper/helper-linux-$arch ./dill/internal/envhelper/helper || exit 1; \
    done
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -tags "${GOFLAGS#-tags=},embedhelper" -ldflags "-s -w -X main.version=$VERSION" -o /out/ ./cmd/brine ./cmd/brinectl ./dill/cmd/dill

# --- pkl --------------------------------------------------------------------
# Checked against the digest Dill pins for this version. A PKL_VERSION the file
# does not pin fails the build.
FROM --platform=$BUILDPLATFORM golang:1.26-alpine@sha256:4d2cf55d41880773be5cf6ad35fbdd53d3555d44e476a7892594482eac973bbe AS pkl
ARG TARGETARCH
ARG PKL_VERSION=0.31.1
COPY dill/internal/loader/pkl-toolchain.json /tmp/pkl-toolchain.json
RUN set -eux; \
    case "$TARGETARCH" in \
      amd64) pkl_arch=amd64 ;; \
      arm64) pkl_arch=aarch64 ;; \
      *) echo "unsupported architecture: $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    wget -qO /pkl "https://github.com/apple/pkl/releases/download/${PKL_VERSION}/pkl-linux-${pkl_arch}"; \
    sha=$(sed -n 's/.*"pkl-linux-'"$pkl_arch"'": *"\([0-9a-f]*\)".*/\1/p' /tmp/pkl-toolchain.json); \
    echo "$sha  /pkl" | sha256sum -c -; \
    chmod 0755 /pkl

# --- runtime ----------------------------------------------------------------
# Brine and Dill are static; Pkl's own binaries need glibc.
FROM debian:trixie-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates git openssh-client \
 && rm -rf /var/lib/apt/lists/*

COPY --from=pkl /pkl /usr/local/bin/pkl
COPY --from=build /out/brine /out/brinectl /out/dill /usr/local/bin/

ENV DILL_PKL_PATH=/usr/local/bin/pkl
RUN mkdir -m 0700 /data
EXPOSE 8080

# Brine writes the address it listens on here, so the check follows --port and
# --bind rather than assuming 8080.
ENV BRINE_HEALTHCHECK_ADDRESS_FILE=/tmp/brine-listen-address
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD ["brine", "healthcheck"]

ENTRYPOINT ["brine", "--data-dir", "/data", "--engine", "docker"]
