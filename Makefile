APP_NAME := gomirror
GO ?= go
BUILD_DIR := build
DIST_DIR := dist
MAIN_PKG := ./cmd/gomirror

# Git 元数据存在时：版本 = VERSION_PREFIX.提交总数；源码 ZIP 无 .git 时读取 SOURCE_VERSION。
VERSION_PREFIX ?= 0.1
SOURCE_VERSION ?= $(shell if [ -f SOURCE_VERSION ]; then cat SOURCE_VERSION; else echo 0.1.14; fi)
# RELEASE_VERSION can pin the exact release when building inside an existing
# Git checkout (where the automatic commit-count version may be older).
RELEASE_VERSION ?= $(SOURCE_VERSION)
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
ifneq ($(strip $(RELEASE_VERSION)),)
VERSION := $(RELEASE_VERSION)
endif
LDFLAGS := -s -w -X 'gomirror/internal/app.version=$(VERSION)' -X 'gomirror/internal/app.buildDate=$(BUILD_DATE)' -X 'gomirror/internal/app.commitCount=$(COMMIT_COUNT)' -X 'gomirror/internal/app.gitHash=$(GIT_HASH)' -X 'gomirror/internal/app.gitMessage=$(GIT_MESSAGE)'
ARM32_GOARM ?= 7

.PHONY: all build run dev test vet check release package source-package linux linux-arm32 linux-armv7 linux-arm64 windows armbian clean help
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

release: check linux linux-arm32 linux-arm64 windows package source-package

linux:
	@mkdir -p $(DIST_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/$(APP_NAME)-linux-amd64 $(MAIN_PKG)

linux-arm32:
	@mkdir -p $(DIST_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=$(ARM32_GOARM) $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/$(APP_NAME)-linux-armv7 $(MAIN_PKG)

linux-armv7: linux-arm32

linux-arm64:
	@mkdir -p $(DIST_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/$(APP_NAME)-linux-arm64 $(MAIN_PKG)

armbian: check linux-arm32 linux-arm64

windows:
	@mkdir -p $(DIST_DIR)
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/$(APP_NAME)-windows-amd64.exe $(MAIN_PKG)

# 仅将已编译程序和说明放入运行包；adb/platform-tools 与 scrcpy-server 都不预置。
package: linux linux-arm32 linux-arm64 windows
	./scripts/package.sh "$(VERSION)"

source-package:
	./scripts/package-source.sh "$(VERSION)"

clean:
	rm -rf $(BUILD_DIR) $(DIST_DIR)

help:
	@printf '%s\n' \
	'make                 测试并编译 Windows x64 / Linux amd64 / ARMv7 / ARM64，生成 dist/ 运行包' \
	'make                 默认使用 SOURCE_VERSION，保证源码包/旧 Git 仓库版本一致' \
	'RELEASE_VERSION=0.1.14 make  显式固定发布版本' \
	'make build           编译当前平台到 build/gomirror' \
	'make run             编译并运行当前平台' \
	'make dev             go run 开发模式' \
	'make test            运行单元测试' \
	'make vet             Go 静态检查' \
	'make release         测试、交叉编译全部目标并生成 ZIP' \
	'make linux           只编译 Linux amd64' \
	'make linux-arm32     编译 Linux ARMv7 32 位' \
	'make linux-arm64     编译 Linux ARM64' \
	'make armbian         测试并编译 Armbian ARMv7 + ARM64' \
	'make windows         只编译 Windows x64' \
	'make package         生成 dist/gomirror-v$(VERSION).zip 运行包' \
	'make source-package  生成不含二进制/依赖的源码 ZIP' \
	'make clean           删除 build/ 和 dist/' \
	'make help            显示帮助'
