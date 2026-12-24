# syntax=docker/dockerfile:1

# Stage 1: Build static SPA bundle with Node 22 + pnpm + Vite
FROM node:22-alpine AS web-builder
WORKDIR /src/web
ENV COREPACK_ENABLE_DOWNLOAD_PROMPT=0
RUN corepack enable
COPY web/package.json web/pnpm-lock.yaml* web/pnpm-workspace.yaml* ./
RUN if [ -f pnpm-lock.yaml ]; then pnpm install --frozen-lockfile; else pnpm install; fi
COPY web/ ./
RUN pnpm run build

# Stage 2: Build single self-contained Go binary with embedded React SPA
FROM golang:1.26-alpine AS go-builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY migrations/ ./migrations/
COPY web/*.go ./web/
COPY --from=web-builder /src/web/dist /src/web/dist
RUN CGO_ENABLED=0 GOOS=linux go build -tags embedweb -trimpath -ldflags="-s -w" -o /out/tersewire ./cmd/tersewire

# Stage 3: Minimal self-contained runtime image (zero external services)
FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S tersewire \
    && adduser -S -G tersewire tersewire \
    && mkdir -p /app /data/media /data/certs /data/geoip \
    && chown -R tersewire:tersewire /app /data

WORKDIR /app
COPY --from=go-builder --chown=tersewire:tersewire /out/tersewire /app/tersewire

ENV PORT=8080 \
    DATA_DIR=/data \
    MEDIA_DIR=/data/media

USER tersewire
EXPOSE 8080
HEALTHCHECK --interval=10s --timeout=3s --start-period=10s --retries=5 \
    CMD wget --no-verbose --tries=1 --spider http://127.0.0.1:8080/api/v1/health || exit 1
ENTRYPOINT ["/app/tersewire"]
