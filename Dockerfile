FROM node:20-alpine AS frontend-builder
WORKDIR /frontend
COPY frontend/package.json frontend/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm \
    npm ci
COPY frontend/ ./
RUN npm run build

# go.mod 要求 go >= 1.26.0 且 toolchain go1.26.11；GOTOOLCHAIN=local 不会自动下载工具链，
# 因此基础镜像的 Go 版本必须 >= 1.26.11（golang:1.26-bookworm 跟随 1.26 最新补丁）
FROM golang:1.26-bookworm AS go-builder
ENV GOTOOLCHAIN=local
RUN apt-get update && apt-get install -y --no-install-recommends \
    build-essential \
    git \
    libsqlite3-dev \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /build
COPY go.mod go.sum ./
COPY pkg/vfsplugin/ ./pkg/vfsplugin/
COPY pkg/ptadapter/ ./pkg/ptadapter/
RUN GOWORK=off go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY pkg/ ./pkg/
COPY plugins/ ./plugins/
COPY drivers/ ./drivers/
COPY sources/ ./sources/
COPY downloaders/ ./downloaders/
ARG TARGETOS=linux
ARG TARGETARCH

# caddy、server 与外置三域插件均使用纯静态/标准编译，核心与插件二进制完全解耦
# 说明: caddy 是开源框架无需混淆；server 高度依赖 GORM（反射读结构体字段名
# 和 struct tag 生成 SQL），garble 会混淆字段名/标签导致数据库迁移失败
RUN --mount=type=cache,target=/root/.cache/go-build \
    GOWORK=off CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -ldflags="-s -w" \
    -tags "nobadger,nomysql,nopgx,nocgo" \
    -o /out/caddy ./cmd/caddy/

RUN --mount=type=cache,target=/root/.cache/go-build \
    GOWORK=off CGO_ENABLED=1 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -ldflags="-s -w" \
    -o /out/server ./cmd/server/

RUN --mount=type=cache,target=/root/.cache/go-build \
    set -e; \
    mkdir -p /out/drivers /out/sources /out/downloaders && \
    for drv in webdav openlist 115 123pan guangyapan alipan cloud189; do \
        (cd "drivers/${drv}" && GOWORK=off go mod download && \
         CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -ldflags="-s -w" -o "/out/drivers/hexgate-driver-${drv}" .); \
    done && \
    for src in pansou tg anime pt dian115; do \
        (cd "sources/${src}" && GOWORK=off go mod download && \
         CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -ldflags="-s -w" -o "/out/sources/hexgate-source-${src}" .); \
    done && \
    for dl in qbittorrent transmission; do \
        (cd "downloaders/${dl}" && GOWORK=off go mod download && \
         CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -ldflags="-s -w" -o "/out/downloaders/hexgate-downloader-${dl}" .); \
    done

FROM debian:bookworm-slim

WORKDIR /app

RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates \
    curl \
    tini \
    tzdata \
    libsqlite3-0 \
    && rm -rf /var/lib/apt/lists/*

ENV TZ=Asia/Shanghai \
    HEXGATE_PLUGIN_DIR=/app/plugins/drivers:/app/plugins/sources:/app/plugins/downloaders:/data/plugins/drivers:/data/plugins/sources:/data/plugins/downloaders

COPY --from=go-builder /out/caddy /usr/local/bin/caddy
COPY --from=go-builder /out/server /usr/local/bin/hexgate-server
COPY --from=go-builder /out/drivers/ /app/plugins/drivers/
COPY --from=go-builder /out/sources/ /app/plugins/sources/
COPY --from=go-builder /out/downloaders/ /app/plugins/downloaders/

COPY data/config.example.yaml /app/config.example.yaml

COPY --from=frontend-builder /frontend/dist /app/frontend/dist

RUN mkdir -p /data /data/plugins/drivers /data/plugins/sources /data/plugins/downloaders /strm /data/log /media

COPY entrypoint.sh /entrypoint.sh
RUN chmod +x /entrypoint.sh

EXPOSE 2083 2084

VOLUME ["/data", "/strm", "/media"]

ENTRYPOINT ["/usr/bin/tini", "--", "/entrypoint.sh"]
CMD ["caddy", "run", "--config", "/data/Caddyfile", "--adapter", "caddyfile"]
