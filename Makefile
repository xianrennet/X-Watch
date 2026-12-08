# 交叉编译所有产物到 dist/，并把 Agent 二进制打包进主控（供一键安装下载）
# Author: xianrennet@qq.com
.PHONY: build master agent-linux agent-win agent-bins release docker clean

build: release

# 单文件发布版：Windows / Linux（纯 Go SQLite 驱动，无需 CGO）
release: agent-bins
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o dist/x-watch-master-windows-amd64.exe ./cmd/master
	CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o dist/x-watch-master-linux-amd64 ./cmd/master
	CGO_ENABLED=0 GOOS=linux   GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o dist/x-watch-master-linux-arm64 ./cmd/master
	@ls -lh dist/x-watch-master-*

master: agent-bins
	CGO_ENABLED=0 go build -ldflags "-s -w" -o dist/x-watch-master ./cmd/master

agent-linux:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o dist/x-watch-agent-linux-amd64 ./cmd/agent
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o dist/x-watch-agent-linux-arm64 ./cmd/agent
	# OpenWrt / 路由器：arm 用 GOARM=5（softfloat，兼容 armv5/6/7），MIPS 用 softfloat 兼容无 FPU 的 SoC
	CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=5 go build -trimpath -ldflags "-s -w" -o dist/x-watch-agent-linux-arm ./cmd/agent
	CGO_ENABLED=0 GOOS=linux GOARCH=mipsle GOMIPS=softfloat go build -trimpath -ldflags "-s -w" -o dist/x-watch-agent-linux-mipsle ./cmd/agent
	CGO_ENABLED=0 GOOS=linux GOARCH=mips GOMIPS=softfloat go build -trimpath -ldflags "-s -w" -o dist/x-watch-agent-linux-mips ./cmd/agent

agent-win:
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o dist/x-watch-agent-windows-amd64.exe ./cmd/agent

# 将 Agent 二进制复制到主控 embed 目录（主控内嵌 Agent，支持一键安装）
agent-bins: agent-linux agent-win
	mkdir -p cmd/master/binaries
	# 先清理旧命名残留（曾用 x-watch-agent-*），避免重复 agent 被 go:embed 一并打入主控导致体积虚增
	rm -f cmd/master/binaries/x-watch-agent-linux-amd64 cmd/master/binaries/x-watch-agent-linux-arm64 cmd/master/binaries/x-watch-agent-windows-amd64.exe
	cp dist/x-watch-agent-linux-amd64 cmd/master/binaries/agent-linux-amd64
	cp dist/x-watch-agent-linux-arm64 cmd/master/binaries/agent-linux-arm64
	cp dist/x-watch-agent-linux-arm cmd/master/binaries/agent-linux-arm
	cp dist/x-watch-agent-linux-mipsle cmd/master/binaries/agent-linux-mipsle
	cp dist/x-watch-agent-linux-mips cmd/master/binaries/agent-linux-mips
	cp dist/x-watch-agent-windows-amd64.exe cmd/master/binaries/agent-windows-amd64.exe

docker:
	docker compose up -d --build

clean:
	rm -rf dist
