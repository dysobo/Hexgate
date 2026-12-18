.PHONY: build-frontend build-go build-core build-drivers build-sources build-downloaders package-release verify-core-deps test-all generate-caddyfile start-caddy start-server start stop clean help

# 启用并行编译（4线程）
MAKEFLAGS += -j8

# 项目根目录
PROJECT_ROOT := $(shell pwd)
GO_SOURCES := $(shell find $(PROJECT_ROOT)/cmd $(PROJECT_ROOT)/internal $(PROJECT_ROOT)/plugins $(PROJECT_ROOT)/pkg $(PROJECT_ROOT)/drivers $(PROJECT_ROOT)/sources $(PROJECT_ROOT)/downloaders -name '*.go' 2>/dev/null)
GO ?= $(shell if command -v go >/dev/null 2>&1; then command -v go; elif [ -x /opt/homebrew/bin/go ]; then echo /opt/homebrew/bin/go; elif [ -x /usr/local/go/bin/go ]; then echo /usr/local/go/bin/go; elif [ -x /usr/local/bin/go ]; then echo /usr/local/bin/go; fi)

# 二进制文件
CADDY_BIN := $(PROJECT_ROOT)/caddy
SERVER_BIN := $(PROJECT_ROOT)/server
DRIVER_DIR := $(PROJECT_ROOT)/plugins/drivers
SOURCE_DIR := $(PROJECT_ROOT)/plugins/sources
DOWNLOADER_DIR := $(PROJECT_ROOT)/plugins/downloaders
WEBDAV_DRIVER_BIN := $(DRIVER_DIR)/hexgate-driver-webdav
OPENLIST_DRIVER_BIN := $(DRIVER_DIR)/hexgate-driver-openlist
P115_DRIVER_BIN := $(DRIVER_DIR)/hexgate-driver-115
PAN123_DRIVER_BIN := $(DRIVER_DIR)/hexgate-driver-123pan
GUANGYA_DRIVER_BIN := $(DRIVER_DIR)/hexgate-driver-guangyapan
ALIPAN_DRIVER_BIN := $(DRIVER_DIR)/hexgate-driver-alipan
CLOUD189_DRIVER_BIN := $(DRIVER_DIR)/hexgate-driver-cloud189
PANSOU_SOURCE_BIN := $(SOURCE_DIR)/hexgate-source-pansou
TG_SOURCE_BIN := $(SOURCE_DIR)/hexgate-source-tg
ANIME_SOURCE_BIN := $(SOURCE_DIR)/hexgate-source-anime
PT_SOURCE_BIN := $(SOURCE_DIR)/hexgate-source-pt
DIAN115_SOURCE_BIN := $(SOURCE_DIR)/hexgate-source-dian115
QB_DOWNLOADER_BIN := $(DOWNLOADER_DIR)/hexgate-downloader-qbittorrent
TR_DOWNLOADER_BIN := $(DOWNLOADER_DIR)/hexgate-downloader-transmission

# 配置文件
CONFIG_FILE := $(PROJECT_ROOT)/data/config.yaml
CADDYFILE := $(PROJECT_ROOT)/data/Caddyfile
LOG_DIR := $(PROJECT_ROOT)/data/log
RUN_DIR := $(PROJECT_ROOT)/data/run
SERVER_PID := $(RUN_DIR)/server.pid
CADDY_PID := $(RUN_DIR)/caddy.pid
SERVER_LOG := $(LOG_DIR)/server.log
CADDY_LOG := $(LOG_DIR)/caddy.log

# 环境变量
export CADDY_CONFIG := $(CONFIG_FILE)
export CONFIG_PATH := $(CONFIG_FILE)
export SERVER_PORT := 2084
SERVER_LDFLAGS := -s -w

# 默认目标
all: start

# 编译前端
build-frontend:
	@echo "=== 编译前端 ==="
	cd frontend && npm run build

check-go:
	@if [ -z "$(GO)" ]; then \
		echo "未找到 Go，请安装 Go 或将 go 加入 PATH"; \
		exit 1; \
	fi

# 编译各个 Go 二进制文件（独立目标，可并行；GOWORK=off 确保内核与各外部插件严格按各自 go.mod 隔离构建）
$(CADDY_BIN): $(GO_SOURCES) go.mod go.sum | check-go
	@echo "=== 编译 Caddy ==="
	GOWORK=off CGO_ENABLED=0 $(GO) build -ldflags="-s -w" -o $(CADDY_BIN) ./cmd/caddy/

$(SERVER_BIN): $(GO_SOURCES) go.mod go.sum Makefile | check-go
	@echo "=== 编译 server ==="
	GOWORK=off $(GO) build -ldflags="$(SERVER_LDFLAGS)" -o $(SERVER_BIN) ./cmd/server/

$(WEBDAV_DRIVER_BIN): $(GO_SOURCES) drivers/webdav/go.mod pkg/vfsplugin/go.mod | check-go
	@echo "=== 编译 WebDAV 驱动插件 ==="
	@mkdir -p $(DRIVER_DIR)
	GOWORK=off $(GO) build -C drivers/webdav -ldflags="$(SERVER_LDFLAGS)" -o $(WEBDAV_DRIVER_BIN) .

$(OPENLIST_DRIVER_BIN): $(GO_SOURCES) drivers/openlist/go.mod pkg/vfsplugin/go.mod | check-go
	@echo "=== 编译 OpenList 驱动插件 ==="
	@mkdir -p $(DRIVER_DIR)
	GOWORK=off $(GO) build -C drivers/openlist -ldflags="$(SERVER_LDFLAGS)" -o $(OPENLIST_DRIVER_BIN) .

$(P115_DRIVER_BIN): $(GO_SOURCES) drivers/115/go.mod pkg/vfsplugin/go.mod | check-go
	@echo "=== 编译 115 驱动插件 ==="
	@mkdir -p $(DRIVER_DIR)
	GOWORK=off $(GO) build -C drivers/115 -ldflags="$(SERVER_LDFLAGS)" -o $(P115_DRIVER_BIN) .

$(PAN123_DRIVER_BIN): $(GO_SOURCES) drivers/123pan/go.mod pkg/vfsplugin/go.mod | check-go
	@echo "=== 编译 123云盘 驱动插件 ==="
	@mkdir -p $(DRIVER_DIR)
	GOWORK=off $(GO) build -C drivers/123pan -ldflags="$(SERVER_LDFLAGS)" -o $(PAN123_DRIVER_BIN) .

$(GUANGYA_DRIVER_BIN): $(GO_SOURCES) drivers/guangyapan/go.mod pkg/vfsplugin/go.mod | check-go
	@echo "=== 编译 光鸭云盘 驱动插件 ==="
	@mkdir -p $(DRIVER_DIR)
	GOWORK=off $(GO) build -C drivers/guangyapan -ldflags="$(SERVER_LDFLAGS)" -o $(GUANGYA_DRIVER_BIN) .

$(ALIPAN_DRIVER_BIN): $(GO_SOURCES) drivers/alipan/go.mod pkg/vfsplugin/go.mod | check-go
	@echo "=== 编译 阿里云盘 驱动插件 ==="
	@mkdir -p $(DRIVER_DIR)
	GOWORK=off $(GO) build -C drivers/alipan -ldflags="$(SERVER_LDFLAGS)" -o $(ALIPAN_DRIVER_BIN) .

$(CLOUD189_DRIVER_BIN): $(GO_SOURCES) drivers/cloud189/go.mod pkg/vfsplugin/go.mod | check-go
	@echo "=== 编译 天翼云盘 驱动插件 ==="
	@mkdir -p $(DRIVER_DIR)
	GOWORK=off $(GO) build -C drivers/cloud189 -ldflags="$(SERVER_LDFLAGS)" -o $(CLOUD189_DRIVER_BIN) .

build-drivers: $(WEBDAV_DRIVER_BIN) $(OPENLIST_DRIVER_BIN) $(P115_DRIVER_BIN) $(PAN123_DRIVER_BIN) $(GUANGYA_DRIVER_BIN) $(ALIPAN_DRIVER_BIN) $(CLOUD189_DRIVER_BIN)

$(PANSOU_SOURCE_BIN): $(GO_SOURCES) sources/pansou/go.mod pkg/vfsplugin/go.mod | check-go
	@echo "=== 编译 PanSou 网盘源插件 ==="
	@mkdir -p $(SOURCE_DIR)
	GOWORK=off $(GO) build -C sources/pansou -ldflags="$(SERVER_LDFLAGS)" -o $(PANSOU_SOURCE_BIN) .

$(TG_SOURCE_BIN): $(GO_SOURCES) sources/tg/go.mod pkg/vfsplugin/go.mod | check-go
	@echo "=== 编译 Telegram 公开频道源插件 ==="
	@mkdir -p $(SOURCE_DIR)
	GOWORK=off $(GO) build -C sources/tg -ldflags="$(SERVER_LDFLAGS)" -o $(TG_SOURCE_BIN) .

$(ANIME_SOURCE_BIN): $(GO_SOURCES) sources/anime/go.mod pkg/vfsplugin/go.mod | check-go
	@echo "=== 编译动漫 / 公开 BT 源插件 ==="
	@mkdir -p $(SOURCE_DIR)
	GOWORK=off $(GO) build -C sources/anime -ldflags="$(SERVER_LDFLAGS)" -o $(ANIME_SOURCE_BIN) .

$(PT_SOURCE_BIN): $(GO_SOURCES) sources/pt/go.mod pkg/vfsplugin/go.mod | check-go
	@echo "=== 编译声明式 PT 站点引擎插件 ==="
	@mkdir -p $(SOURCE_DIR)
	GOWORK=off $(GO) build -C sources/pt -ldflags="$(SERVER_LDFLAGS)" -o $(PT_SOURCE_BIN) .

$(DIAN115_SOURCE_BIN): $(GO_SOURCES) sources/dian115/go.mod pkg/vfsplugin/go.mod | check-go
	@echo "=== 编译颠影 115 影视库源插件 ==="
	@mkdir -p $(SOURCE_DIR)
	GOWORK=off $(GO) build -C sources/dian115 -ldflags="$(SERVER_LDFLAGS)" -o $(DIAN115_SOURCE_BIN) .

build-sources: $(PANSOU_SOURCE_BIN) $(TG_SOURCE_BIN) $(ANIME_SOURCE_BIN) $(PT_SOURCE_BIN) $(DIAN115_SOURCE_BIN)

$(QB_DOWNLOADER_BIN): $(GO_SOURCES) downloaders/qbittorrent/go.mod pkg/vfsplugin/go.mod | check-go
	@echo "=== 编译 qBittorrent 下载器插件 ==="
	@mkdir -p $(DOWNLOADER_DIR)
	GOWORK=off $(GO) build -C downloaders/qbittorrent -ldflags="$(SERVER_LDFLAGS)" -o $(QB_DOWNLOADER_BIN) .

$(TR_DOWNLOADER_BIN): $(GO_SOURCES) downloaders/transmission/go.mod pkg/vfsplugin/go.mod | check-go
	@echo "=== 编译 Transmission 下载器插件 ==="
	@mkdir -p $(DOWNLOADER_DIR)
	GOWORK=off $(GO) build -C downloaders/transmission -ldflags="$(SERVER_LDFLAGS)" -o $(TR_DOWNLOADER_BIN) .

build-downloaders: $(QB_DOWNLOADER_BIN) $(TR_DOWNLOADER_BIN)

# 仅编译纯内核二进制（frontend + caddy + server，不包含任何网盘驱动）
build-core: build-frontend $(CADDY_BIN) $(SERVER_BIN)
	@echo "=== 纯内核 hexgate-core 构建完成 ==="

# 校验内核依赖树不包含任何网盘驱动 SDK
verify-core-deps:
	@echo "=== 校验 cmd/server 与 cmd/caddy 纯内核依赖树 ==="
	@bad=$$(GOWORK=off $(GO) list -deps ./cmd/server ./cmd/caddy | grep -E "driver115|driver115open|webdav|openlist|go-123pan|guangyaclient-go|aliyun-oss|crypt2go|aead/ecdh" || true); \
	if [ -n "$$bad" ]; then \
		echo "发现非内核驱动依赖:"; \
		echo "$$bad"; \
		exit 1; \
	fi
	@echo "纯内核依赖树校验通过（零具体网盘驱动依赖）"

# 运行主程序、契约包与全部外部驱动/资源源插件测试
test-all: | check-go
	@echo "=== 运行全模块单元测试 ==="
	GOWORK=off $(GO) test -count=1 ./...
	GOWORK=off $(GO) test -C pkg/vfsplugin -count=1 ./...
	GOWORK=off $(GO) test -C drivers/webdav -count=1 ./...
	GOWORK=off $(GO) test -C drivers/openlist -count=1 ./...
	GOWORK=off $(GO) test -C drivers/115 -count=1 ./...
	GOWORK=off $(GO) test -C drivers/123pan -count=1 ./...
	GOWORK=off $(GO) test -C drivers/guangyapan -count=1 ./...
	GOWORK=off $(GO) test -C drivers/alipan -count=1 ./...
	GOWORK=off $(GO) test -C drivers/cloud189 -count=1 ./...
	GOWORK=off $(GO) test -C sources/pansou -count=1 ./...
	GOWORK=off $(GO) test -C sources/tg -count=1 ./...
	GOWORK=off $(GO) test -C sources/anime -count=1 ./...
	GOWORK=off $(GO) test -C sources/pt -count=1 ./...
	GOWORK=off $(GO) test -C sources/dian115 -count=1 ./...
	GOWORK=off $(GO) test -C downloaders/qbittorrent -count=1 ./...
	GOWORK=off $(GO) test -C downloaders/transmission -count=1 ./...

# 打包纯内核包与可热插拔驱动/源/下载器插件发布包
package-release: build-core build-drivers build-sources build-downloaders
	@echo "=== 生成多产物发布包 ==="
	@os=$$($(GO) env GOOS); arch=$$($(GO) env GOARCH); \
	out=$(PROJECT_ROOT)/dist; \
	stage=$$out/.stage; \
	rm -rf "$$stage"; \
	mkdir -p "$$out" "$$stage/core/data" "$$stage/core/frontend"; \
	cp $(SERVER_BIN) "$$stage/core/hexgate-server"; \
	cp $(CADDY_BIN) "$$stage/core/caddy"; \
	cp $(PROJECT_ROOT)/data/config.example.yaml "$$stage/core/data/config.example.yaml"; \
	cp -R $(PROJECT_ROOT)/frontend/dist "$$stage/core/frontend/dist"; \
	tar -czf "$$out/hexgate-core-$$os-$$arch.tar.gz" -C "$$stage/core" .; \
	for drv in webdav openlist 115 123pan guangyapan alipan cloud189; do \
		tar -czf "$$out/hexgate-driver-$$drv-$$os-$$arch.tar.gz" -C "$(DRIVER_DIR)" "hexgate-driver-$$drv"; \
	done; \
	for src in pansou tg anime pt dian115; do \
		tar -czf "$$out/hexgate-source-$$src-$$os-$$arch.tar.gz" -C "$(SOURCE_DIR)" "hexgate-source-$$src"; \
	done; \
	for dl in qbittorrent transmission; do \
		tar -czf "$$out/hexgate-downloader-$$dl-$$os-$$arch.tar.gz" -C "$(DOWNLOADER_DIR)" "hexgate-downloader-$$dl"; \
	done; \
	rm -rf "$$stage"; \
	ls -lh "$$out"

# 编译所有 Go 二进制文件（并行执行）
build-go: $(CADDY_BIN) $(SERVER_BIN) build-drivers build-sources build-downloaders
	@echo "=== Go 二进制文件与全部外部插件编译完成（并行） ==="

# 兼容旧命令名
build-no-obf:
	@$(MAKE) build-go

# 完整构建
build: build-frontend build-go
	@echo "=== 构建完成 ==="

# 生成 Caddyfile
generate-caddyfile:
	@echo "=== 生成 Caddyfile ==="
	$(SERVER_BIN) -generate-caddyfile -config $(CONFIG_FILE) -out $(CADDYFILE) -log-dir $(LOG_DIR)

# 启动 Caddy
start-caddy: generate-caddyfile
	@echo "=== 启动 Caddy ==="
	$(CADDY_BIN) run --config $(CADDYFILE) --adapter caddyfile

# 启动管理服务器
start-server:
	@echo "=== 启动管理服务器 ==="
	$(SERVER_BIN)



# 启动所有服务 (先构建)
start: stop build
	@echo "=== 初始化配置 ==="
	@mkdir -p $(PROJECT_ROOT)/data $(PROJECT_ROOT)/data/log $(PROJECT_ROOT)/data/run $(PROJECT_ROOT)/strm $(PROJECT_ROOT)/media
	@if [ ! -f $(CONFIG_FILE) ]; then \
		echo "从模板创建 config.yaml"; \
		cp $(PROJECT_ROOT)/data/config.example.yaml $(CONFIG_FILE); \
		sed -i.bak 's|output_dir: "/strm/|output_dir: "$(PROJECT_ROOT)/strm/|g' $(CONFIG_FILE); \
		sed -i.bak 's|output_dir: /strm/|output_dir: $(PROJECT_ROOT)/strm/|g' $(CONFIG_FILE); \
		sed -i.bak 's|cache_file: "/data/.strm_cache.json"|cache_file: "$(PROJECT_ROOT)/data/.strm_cache.json"|g' $(CONFIG_FILE); \
		sed -i.bak 's|cache_file: /data/.strm_cache.json|cache_file: $(PROJECT_ROOT)/data/.strm_cache.json|g' $(CONFIG_FILE); \
		sed -i.bak 's|local_path: "/media"|local_path: "$(PROJECT_ROOT)/media"|g' $(CONFIG_FILE); \
		sed -i.bak 's|local_path: /media|local_path: $(PROJECT_ROOT)/media|g' $(CONFIG_FILE); \
		rm -f $(CONFIG_FILE).bak; \
		echo "配置已初始化，请填写账号密码等配置后重新启动"; \
		exit 1; \
	fi
	@echo "=== 启动所有服务 ==="
	@$(SERVER_BIN) -generate-caddyfile -config $(CONFIG_FILE) -out $(CADDYFILE) -log-dir $(LOG_DIR)
	@nohup $(CADDY_BIN) run --config $(CADDYFILE) --adapter caddyfile > $(CADDY_LOG) 2>&1 & echo $$! > $(CADDY_PID)
	@nohup env CONFIG_PATH=$(CONFIG_FILE) SERVER_PORT=$(SERVER_PORT) $(SERVER_BIN) > $(SERVER_LOG) 2>&1 & echo $$! > $(SERVER_PID)
	@sleep 1
	@if ! kill -0 $$(cat $(CADDY_PID)) 2>/dev/null; then \
		echo "Caddy 启动失败，最近日志:"; \
		tail -n 50 $(CADDY_LOG) 2>/dev/null || true; \
		exit 1; \
	fi
	@if ! kill -0 $$(cat $(SERVER_PID)) 2>/dev/null; then \
		echo "管理服务器启动失败，最近日志:"; \
		tail -n 50 $(SERVER_LOG) 2>/dev/null || true; \
		exit 1; \
	fi
	@echo "管理面板: http://127.0.0.1:$(SERVER_PORT)/"
	@echo "Caddy 入口: http://127.0.0.1:2083/"
	@echo "日志文件: $(SERVER_LOG) / $(CADDY_LOG)"

# 启动所有服务 (不构建，直接启动)
start-no-build: stop
	@echo "=== 初始化配置 ==="
	@mkdir -p $(PROJECT_ROOT)/data $(PROJECT_ROOT)/data/log $(PROJECT_ROOT)/data/run $(PROJECT_ROOT)/strm $(PROJECT_ROOT)/media
	@if [ ! -f $(CONFIG_FILE) ]; then \
		echo "从模板创建 config.yaml"; \
		cp $(PROJECT_ROOT)/data/config.example.yaml $(CONFIG_FILE); \
		sed -i.bak 's|output_dir: "/strm/|output_dir: "$(PROJECT_ROOT)/strm/|g' $(CONFIG_FILE); \
		sed -i.bak 's|output_dir: /strm/|output_dir: $(PROJECT_ROOT)/strm/|g' $(CONFIG_FILE); \
		sed -i.bak 's|cache_file: "/data/.strm_cache.json"|cache_file: "$(PROJECT_ROOT)/data/.strm_cache.json"|g' $(CONFIG_FILE); \
		sed -i.bak 's|cache_file: /data/.strm_cache.json|cache_file: $(PROJECT_ROOT)/data/.strm_cache.json|g' $(CONFIG_FILE); \
		sed -i.bak 's|local_path: "/media"|local_path: "$(PROJECT_ROOT)/media"|g' $(CONFIG_FILE); \
		sed -i.bak 's|local_path: /media|local_path: $(PROJECT_ROOT)/media|g' $(CONFIG_FILE); \
		rm -f $(CONFIG_FILE).bak; \
		echo "配置已初始化，请填写账号密码等配置后重新启动"; \
		exit 1; \
	fi
	@echo "=== 启动所有服务 ==="
	@$(SERVER_BIN) -generate-caddyfile -config $(CONFIG_FILE) -out $(CADDYFILE) -log-dir $(LOG_DIR)
	@nohup $(CADDY_BIN) run --config $(CADDYFILE) --adapter caddyfile > $(CADDY_LOG) 2>&1 & echo $$! > $(CADDY_PID)
	@nohup env CONFIG_PATH=$(CONFIG_FILE) SERVER_PORT=$(SERVER_PORT) $(SERVER_BIN) > $(SERVER_LOG) 2>&1 & echo $$! > $(SERVER_PID)
	@sleep 1
	@if ! kill -0 $$(cat $(CADDY_PID)) 2>/dev/null; then \
		echo "Caddy 启动失败，最近日志:"; \
		tail -n 50 $(CADDY_LOG) 2>/dev/null || true; \
		exit 1; \
	fi
	@if ! kill -0 $$(cat $(SERVER_PID)) 2>/dev/null; then \
		echo "管理服务器启动失败，最近日志:"; \
		tail -n 50 $(SERVER_LOG) 2>/dev/null || true; \
		exit 1; \
	fi
	@echo "管理面板：http://127.0.0.1:$(SERVER_PORT)/"
	@echo "Caddy 入口：http://127.0.0.1:2083/"
	@echo "日志文件：$(SERVER_LOG) / $(CADDY_LOG)"

# 停止所有服务
stop:
	@echo "=== 停止所有服务 ==="
	@mkdir -p $(RUN_DIR)
	@for pidfile in $(SERVER_PID) $(CADDY_PID); do \
		if [ -f "$$pidfile" ]; then \
			pid=$$(cat "$$pidfile"); \
			if [ -n "$$pid" ] && kill -0 "$$pid" 2>/dev/null; then \
				cmd=$$(ps -p "$$pid" -o command= 2>/dev/null || true); \
				case "$$cmd" in \
					*"$(SERVER_BIN)"*|*"$(CADDY_BIN)"*) \
						echo "停止 $$pid ($$cmd)"; \
						kill "$$pid" 2>/dev/null || true; \
						;; \
					*) \
						echo "跳过 $$pid，不像是本项目进程"; \
						;; \
				esac; \
			fi; \
			rm -f "$$pidfile"; \
		fi; \
	done
	@sleep 1
	@for port in $(SERVER_PORT) 2083 2019; do \
		for pid in $$(lsof -nP -tiTCP:$$port -sTCP:LISTEN 2>/dev/null || true); do \
			cmd=$$(ps -p "$$pid" -o command= 2>/dev/null || true); \
			case "$$cmd" in \
				*"$(SERVER_BIN)"*|*"$(CADDY_BIN)"*|*"./server"*|*"./caddy"*) \
					echo "停止监听端口 $$port 的本项目进程 $$pid"; \
					kill "$$pid" 2>/dev/null || true; \
					;; \
			esac; \
		done; \
	done

# 清理构建文件
clean:
	@echo "=== 清理构建文件 ==="
	rm -f $(CADDY_BIN) $(SERVER_BIN)
	rm -rf $(DRIVER_DIR) $(SOURCE_DIR) $(DOWNLOADER_DIR) frontend/dist $(PROJECT_ROOT)/dist

# 帮助信息
help:
	@echo "可用命令:"
	@echo "  make build           - 编译前端、纯内核与全部外置驱动插件"
	@echo "  make build-core      - 仅编译纯内核（frontend + caddy + server）"
	@echo "  make build-drivers   - 仅编译全部外置网盘驱动插件 (hexgate-driver-*)"
	@echo "  make build-frontend  - 仅编译前端"
	@echo "  make build-go        - 仅编译全部 Go 二进制（caddy/server + plugins）"
	@echo "  make package-release - 打包纯内核 tar.gz 与各驱动独立热插拔包"
	@echo "  make verify-core-deps- 检查 cmd/server 与 cmd/caddy 零网盘 SDK 依赖"
	@echo "  make test-all        - 运行主程序、pkg/vfsplugin 与全部插件测试"
	@echo "  make build-no-obf    - 兼容旧命令，等同于 make build-go"
	@echo "  make start           - 构建并启动所有服务"
	@echo "  make start-no-build  - 不构建，直接启动所有服务"
	@echo "  make stop            - 停止管理服务器和 Caddy"
	@echo "  make start-caddy     - 启动 Caddy (需要先构建)"
	@echo "  make start-server    - 启动管理服务器 (需要先构建)"
	@echo "  make clean           - 清理构建文件"
	@echo "  make help            - 显示帮助信息"
