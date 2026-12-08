# 主控节点镜像：多阶段构建
# 阶段1：先编译各平台 Agent 二进制（打包进主控，供一键安装下载），再编译主控
FROM golang:1.22-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN mkdir -p cmd/master/binaries && \
    CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -ldflags "-s -w" -o cmd/master/binaries/agent-linux-amd64 ./cmd/agent && \
    CGO_ENABLED=0 GOOS=linux   GOARCH=arm64 go build -ldflags "-s -w" -o cmd/master/binaries/agent-linux-arm64 ./cmd/agent && \
    CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -ldflags "-s -w" -o cmd/master/binaries/agent-windows-amd64.exe ./cmd/agent && \
    CGO_ENABLED=0 GOOS=linux go build -ldflags "-s -w" -o /out/x-watch-agent ./cmd/agent && \
    CGO_ENABLED=0 go build -ldflags "-s -w" -o /out/x-watch-master ./cmd/master

FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata mtr iptables \
    && cp /usr/share/zoneinfo/Asia/Shanghai /etc/localtime \
    && echo "Asia/Shanghai" > /etc/timezone
COPY --from=builder /out/x-watch-master /usr/local/bin/x-watch-master
COPY --from=builder /out/x-watch-agent  /usr/local/bin/x-watch-agent
VOLUME ["/data"]
EXPOSE 18080
ENTRYPOINT ["x-watch-master", "-addr", ":18080", "-data", "/data", "-config", "/data/config.json"]
