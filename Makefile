APP_NAME := gomonitor
GO ?= go
BUILD_DIR := build
DIST_DIR := dist
MAIN_PKG := ./cmd/gomonitor

# 有 .git 时按 Git 提交总数递增版本；源码归档无 .git 时使用 SOURCE_VERSION。
VERSION_PREFIX ?= 0.4
SOURCE_VERSION ?= 0.4.1
BUILD_DATE := $(shell date +%Y%m%d)
GIT_ROOT := $(shell git rev-parse --show-toplevel 2>/dev/null)
ifneq ($(strip $(GIT_ROOT)),)
COMMIT_COUNT := $(shell git rev-list --count HEAD 2>/dev/null || echo 0)
GIT_HASH := $(shell git rev-parse --short HEAD 2>/dev/null || echo no-git)
GIT_MESSAGE := $(shell git log -1 --pretty=%s 2>/dev/null | tr '\n' ' ' | sed "s/'//g" | cut -c1-120)
VERSION := $(VERSION_PREFIX).$(COMMIT_COUNT)
else
COMMIT_COUNT := 0
GIT_HASH := source
GIT_MESSAGE := source-archive-no-git-metadata
VERSION := $(SOURCE_VERSION)
endif
LDFLAGS := -s -w -X 'gomonitor/internal/app.version=$(VERSION)' -X 'gomonitor/internal/app.buildDate=$(BUILD_DATE)' -X 'gomonitor/internal/app.commitCount=$(COMMIT_COUNT)' -X 'gomonitor/internal/app.gitHash=$(GIT_HASH)' -X 'gomonitor/internal/app.gitMessage=$(GIT_MESSAGE)'
ARM32_GOARM ?= 7
DEPLOY_ARCH ?= arm64
DEPLOY_DIR ?= /root/gomonitor
DEPLOY_SERVICE ?= gomonitor.service
DEPLOY_PORT ?= 3001

.PHONY: all build run dev test vet check release linux linux-arm32 linux-armv7 linux-arm64 windows armbian deploy clean help
all: release

build:
	@mkdir -p $(BUILD_DIR)
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BUILD_DIR)/$(APP_NAME) $(MAIN_PKG)

run: build
	./$(BUILD_DIR)/$(APP_NAME)

dev:
	$(GO) run $(MAIN_PKG)

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

check: test vet

release: check linux linux-arm32 linux-arm64 windows

linux:
	@mkdir -p $(DIST_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/$(APP_NAME)-linux-amd64 $(MAIN_PKG)

# Armbian 32 位 ARM（ARMv7 / armhf）。
linux-arm32:
	@mkdir -p $(DIST_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=$(ARM32_GOARM) $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/$(APP_NAME)-linux-armv7 $(MAIN_PKG)

linux-armv7: linux-arm32

# Armbian 64 位 ARM（aarch64）。
linux-arm64:
	@mkdir -p $(DIST_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/$(APP_NAME)-linux-arm64 $(MAIN_PKG)

armbian: check linux-arm32 linux-arm64

# 远程更新魔百盒：make deploy DEPLOY_HOST=root@192.168.31.x
# 默认只上传 ARM64 二进制，不传 data/，远端自动备份、原子替换、重启和健康检查。
deploy:
	@test -n "$(DEPLOY_HOST)" || (echo "用法：make deploy DEPLOY_HOST=root@魔百盒IP"; exit 2)
	@DEPLOY_ARCH="$(DEPLOY_ARCH)" DEPLOY_DIR="$(DEPLOY_DIR)" DEPLOY_SERVICE="$(DEPLOY_SERVICE)" DEPLOY_PORT="$(DEPLOY_PORT)" bash ./deploy/remote-deploy.sh "$(DEPLOY_HOST)"

windows:
	@mkdir -p $(DIST_DIR)
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/$(APP_NAME)-windows-amd64.exe $(MAIN_PKG)

clean:
	rm -rf $(BUILD_DIR) $(DIST_DIR)

help:
	@printf '%s\n' \
	'make                 测试并编译 Linux x64/ARMv7/ARM64 + Windows x64' \
	'make build           编译当前平台到 build/' \
	'make run             编译并运行当前平台' \
	'make dev             go run 开发模式' \
	'make test            运行单元测试' \
	'make vet             Go 静态检查' \
	'make release         测试并交叉编译全部发布目标' \
	'make linux           只编译 Linux x64' \
	'make linux-arm32     编译 Linux ARMv7 32 位' \
	'make linux-arm64     编译 Linux ARM64 64 位' \
	'make armbian         测试并编译 Armbian ARM32 + ARM64' \
	'make deploy DEPLOY_HOST=root@IP  本机构建并远程部署（默认 ARM64）' \
	'make windows         只编译 Windows x64' \
	'make clean           删除构建产物' \
	'make help            显示帮助'
