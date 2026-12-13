# UnionStudio —— 平台内核（平台 + 产品模块）
# 面向 POSIX 环境；Windows 请使用 scripts/build.ps1 与 scripts/release.ps1。

APP     := unionstudio
CMD     := ./cmd/unionstudio
VERSION := $(shell cat VERSION)
OUT     := bin/$(APP)

LDFLAGS := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.buildTime=$(BUILT)
# 更新包验签公钥（hex）。私钥不进仓库，公钥编译进二进制；留空表示不接受带签名的包。
ifneq ($(UPDATE_PUBKEY),)
LDFLAGS += -X unionstudio/platform/update.updatePubKeyHex=$(UPDATE_PUBKEY)
endif

.PHONY: all build test vet fmt fmt-check run clean

all: build

build:
	@mkdir -p bin
	go build -trimpath -ldflags "$(LDFLAGS)" -o $(OUT) $(CMD)
	go build -trimpath -ldflags "-s -w" -o bin/usbuild ./cmd/usbuild

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -l -w .

fmt-check:
	@out=$$(gofmt -l .); if [ -n "$$out" ]; then echo "$$out"; exit 1; fi

run:
	go run $(CMD)

clean:
	rm -rf bin dist
