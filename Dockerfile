# syntax=docker/dockerfile:1

# Stage 1: Build static SPA bundle with Node 22 + pnpm + Vite
FROM node:22-alpine AS web-builder
WORKDIR /src/web
RUN corepack enable
COPY web/package.json web/pnpm-lock.yaml* web/pnpm-workspace.yaml* ./
RUN if [ -f pnpm-lock.yaml ]; then pnpm install --frozen-lockfile; else pnpm install; fi
COPY web/ ./
RUN pnpm run build

# Stage 2: Build static Go 1.24 server binary
FROM golang:1.24-alpine AS go-builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY migrations/ ./migrations/
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/tersewire ./cmd/tersewire

# Stage 3: Minimal self-contained runtime image (zero external services)
FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S tersewire \
    && adduser -S -G tersewire tersewire \
    && mkdir -p /app/web/dist /data/media \
    && chown -R tersewire:tersewire /app /data

WORKDIR /app
COPY --from=go-builder --chown=tersewire:tersewire /out/tersewire /app/tersewire
COPY --from=web-builder --chown=tersewire:tersewire /src/web/dist /app/web/dist

ENV PORT=8080 \
    MEDIA_DIR=/data/media \
    STATIC_DIR=/app/web/dist

USER tersewire
EXPOSE 8080
ENTRYPOINT ["/app/tersewire"]
