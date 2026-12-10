# syntax=docker/dockerfile:1.7

# ==============================================================================
# Stage 1: Build React + Tailwind CSS v4 Dashboard SPA (Vite)
# ==============================================================================
FROM node:22-alpine AS dashboard-builder

WORKDIR /src/web/dashboard

COPY web/dashboard/package*.json ./
RUN if [ -f package-lock.json ]; then \
      npm ci --no-audit --no-fund; \
    else \
      npm install --no-audit --no-fund; \
    fi

COPY web/dashboard/ ./
RUN npm run build

# ==============================================================================
# Stage 2: Build Storefront Tailwind CSS (when web/storefront-css/package.json exists)
# ==============================================================================
FROM node:22-alpine AS storefront-css-builder

WORKDIR /src

COPY internal/storefront/assets ./internal/storefront/assets
COPY internal/storefront/templates ./internal/storefront/templates
COPY web/storefront-css ./web/storefront-css

RUN if [ -f web/storefront-css/package.json ]; then \
      if [ -f web/storefront-css/package-lock.json ]; then \
        npm --prefix web/storefront-css ci --no-audit --no-fund; \
      else \
        npm --prefix web/storefront-css install --no-audit --no-fund; \
      fi && \
      npm --prefix web/storefront-css run build; \
    fi

# ==============================================================================
# Stage 3: Generate templ templates & compile static Go binary (CGO_ENABLED=0)
# ==============================================================================
FROM golang:1.26-bookworm AS go-builder

ARG TARGETOS=linux
ARG TARGETARCH
ARG TEMPL_VERSION=v0.3.1118

WORKDIR /src

# Install templ CLI pinned to go.mod version for reproducible SSR template generation
RUN go install github.com/a-h/templ/cmd/templ@${TEMPL_VERSION}

# Cache Go module downloads
COPY go.mod go.sum ./
RUN go mod download

# Copy application source
COPY cmd ./cmd
COPY data ./data
COPY internal ./internal
COPY web/dashboard/embed.go ./web/dashboard/embed.go

# Inject compiled frontend assets for //go:embed
COPY --from=dashboard-builder /src/web/dashboard/dist ./web/dashboard/dist
COPY --from=storefront-css-builder /src/internal/storefront/assets ./internal/storefront/assets

# Generate Go code from .templ files and build fully static binary
# (includes embedded internal/db/migrations/*.sql for automatic Postgres migrations)
RUN templ generate && \
    mkdir -p /out/uploads && \
    CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-$(go env GOARCH)} \
    go build -trimpath \
      -tags="netgo,osusergo" \
      -ldflags="-s -w" \
      -o /out/server ./cmd/server

# ==============================================================================
# Stage 4: Minimal Distroless Runtime (< 60 MiB RAM target on Dokploy)
# Built-in -healthcheck and AUTO_MIGRATE=true work out of the box on Dokploy.
# ==============================================================================
FROM gcr.io/distroless/static-debian12:nonroot AS runtime

ENV APP_ENV=production \
    PORT=8080 \
    AUTO_MIGRATE=true \
    DB_CONNECT_TIMEOUT=30s \
    STORAGE_LOCAL_DIR=/data/uploads \
    GOMEMLIMIT=48MiB \
    GOGC=50

COPY --from=go-builder /out/server /server
COPY --from=go-builder --chown=nonroot:nonroot /out/uploads /data/uploads

EXPOSE 8080

HEALTHCHECK --interval=15s --timeout=5s --start-period=20s --retries=3 \
    CMD ["/server", "-healthcheck"]

USER nonroot:nonroot

ENTRYPOINT ["/server"]
