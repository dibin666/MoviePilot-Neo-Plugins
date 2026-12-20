SHELL := /bin/bash
GO ?= go
DIST_DIR := dist
STAGE_DIR := dist/.stage
SUBCAL_VER := 2.4.0
IYUU_VER := 3.2.0

.PHONY: help vet test build-linux pack

help:
	@echo "MoviePilot-Neo-Go 插件构建目标："
	@echo "  make vet         - Go 静态检查"
	@echo "  make test        - 运行单元测试"
	@echo "  make build-linux - 交叉编译 linux/amd64 静态二进制"
	@echo "  make pack        - 打包 .tar.gz（扁平根目录，含 manifest.yaml / binary / icon.png / ui/panel.html）"

vet:
	CGO_ENABLED=0 $(GO) vet ./...

test:
	CGO_ENABLED=0 $(GO) test -v -count=1 ./...

build-linux:
	@mkdir -p $(STAGE_DIR)/SubscribeCal/ui $(STAGE_DIR)/IYUUAutoSeed/ui
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags "-s -w" -o $(STAGE_DIR)/SubscribeCal/subscribecal ./plugins/subscribecal
	cp plugins/subscribecal/manifest.yaml plugins/subscribecal/icon.png $(STAGE_DIR)/SubscribeCal/
	cp plugins/subscribecal/ui/panel.html $(STAGE_DIR)/SubscribeCal/ui/panel.html
	chmod 755 $(STAGE_DIR)/SubscribeCal/subscribecal
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags "-s -w" -o $(STAGE_DIR)/IYUUAutoSeed/iyuuautoseed ./plugins/iyuuautoseed
	cp plugins/iyuuautoseed/manifest.yaml plugins/iyuuautoseed/icon.png $(STAGE_DIR)/IYUUAutoSeed/
	cp plugins/iyuuautoseed/ui/panel.html $(STAGE_DIR)/IYUUAutoSeed/ui/panel.html
	chmod 755 $(STAGE_DIR)/IYUUAutoSeed/iyuuautoseed

pack: build-linux
	@mkdir -p $(DIST_DIR)
	tar -C $(STAGE_DIR)/SubscribeCal -czf $(DIST_DIR)/SubscribeCal-$(SUBCAL_VER)-linux-amd64.tar.gz .
	tar -C $(STAGE_DIR)/IYUUAutoSeed -czf $(DIST_DIR)/IYUUAutoSeed-$(IYUU_VER)-linux-amd64.tar.gz .
	@rm -rf $(STAGE_DIR)
	@sha256sum $(DIST_DIR)/*.tar.gz
