# ---- JetLinks Edge Dockerfile ----
# 多架构多阶段构建：node 构建前端 → Go 交叉编译主程序与 6 个官方 v2 插件 → alpine 运行时
# 用法：
#   docker build -t jetlinks-edge:local .
#   docker buildx build --platform linux/amd64,linux/arm64 -t ghcr.io/jhzhang09/jetlinks-edge:latest .
#
# 运行：
#   docker run -d -p 7001:7001 \
#     -v jetlinks-edge-data:/app/data \
#     -v jetlinks-edge-plugins:/app/plugins \
#     ghcr.io/jhzhang09/jetlinks-edge:latest

# ---- 阶段 1：构建前端 ----
FROM --platform=$BUILDPLATFORM node:24-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json* ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

# ---- 阶段 2：交叉编译 Go 二进制与官方 v2 插件 ----
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS go-build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist ./web/dist
ARG TARGETOS=linux
ARG TARGETARCH
ARG VERSION=dev
RUN ARCH="${TARGETARCH:-$(go env GOARCH)}" && \
    CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${ARCH}" go build -ldflags="-s -w -X main.version=${VERSION}" -o /out/jetlinks-edge ./cmd/jetlinks-edge && \
    mkdir -p /out/plugins && \
    for p in south-simulator south-http south-s7 south-mqtt north-webhook north-influxdb; do \
      CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${ARCH}" go build -ldflags="-s -w -X main.version=${VERSION}" -o "/out/plugins/${p}" "./cmd/plugins/${p}" && \
      go run "./cmd/plugins/${p}" --print-manifest > "/out/plugins/${p}.json"; \
    done

# ---- 阶段 3：运行时镜像 ----
FROM alpine:3.25
RUN apk add --no-cache ca-certificates tzdata
WORKDIR /app
RUN addgroup -g 10001 -S jetlinks && adduser -u 10001 -S -G jetlinks -h /app jetlinks
COPY --from=go-build /out/jetlinks-edge /app/jetlinks-edge
COPY config.yaml /app/config.yaml
COPY --from=go-build /out/plugins /app/plugins
COPY plugins/README.md /app/plugins/README.md
RUN mkdir -p /app/data/queue /app/data/backups && chown -R jetlinks:jetlinks /app

ENV JETLINKS_EDGE_WEB_ADDR=0.0.0.0:7001 \
    JETLINKS_EDGE_WEB_STATIC_DIR="" \
    JETLINKS_EDGE_STORAGE_DSN=/app/data/jetlinks-edge.db \
    JETLINKS_EDGE_STORAGE_QUEUE_DIR=/app/data/queue \
    JETLINKS_EDGE_PLUGINS_DIRECTORY=/app/plugins

EXPOSE 7001
VOLUME ["/app/data", "/app/plugins"]
USER jetlinks:jetlinks
HEALTHCHECK --interval=30s --timeout=3s --start-period=10s --retries=3 \
  CMD wget -q -T 2 -O /dev/null http://127.0.0.1:7001/healthz || exit 1
ENTRYPOINT ["/app/jetlinks-edge", "-c", "/app/config.yaml"]
