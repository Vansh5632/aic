.PHONY: build test generate lab-up lab-test lab-down

BIN_DIR := bin
MODULE := github.com/vansh5632/aic
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT := $(shell git rev-parse --short=12 HEAD 2>/dev/null || echo unknown)
LDFLAGS := -s -w -X $(MODULE)/internal/buildinfo.Version=$(VERSION) -X $(MODULE)/internal/buildinfo.Commit=$(COMMIT)
LAUNCHER := target/x86_64-unknown-linux-musl/release/aic-launcher

build: generate $(BIN_DIR)/aic-sidecar
	mkdir -p $(BIN_DIR)
	CGO_ENABLED=1 go build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN_DIR)/aicd ./cmd/aicd
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN_DIR)/aic ./cmd/aic
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN_DIR)/aic-fw ./cmd/aic-fw
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN_DIR)/aic-gateway ./cmd/aic-gateway
	cargo build --release --target x86_64-unknown-linux-musl
	cp $(LAUNCHER) $(BIN_DIR)/aic-launcher

generate:
	buf generate
	sqlc generate

test: $(LAUNCHER) $(BIN_DIR)/aic-sidecar
	buf lint
	CGO_ENABLED=1 go test ./...
	cargo test
	file $(LAUNCHER) | grep -E -q 'statically linked|static-pie linked'
	file $(BIN_DIR)/aic-sidecar | grep -E -q 'statically linked|static-pie linked'
	CGO_ENABLED=0 go build -trimpath -o $(BIN_DIR)/aic-fw ./cmd/aic-fw
	file $(BIN_DIR)/aic-fw | grep -E -q 'statically linked|static-pie linked'
	CGO_ENABLED=0 go build -trimpath -o $(BIN_DIR)/aic-gateway ./cmd/aic-gateway
	file $(BIN_DIR)/aic-gateway | grep -E -q 'statically linked|static-pie linked'

$(BIN_DIR)/aic-sidecar: $(wildcard cmd/aic-sidecar/*.go)
	mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN_DIR)/aic-sidecar ./cmd/aic-sidecar

$(LAUNCHER): $(wildcard launcher/src/*.rs) launcher/build.rs launcher/Cargo.toml proto/launcher/v1/launcher.proto Cargo.toml Cargo.lock .cargo/config.toml
	cargo build --release --target x86_64-unknown-linux-musl

lab-up:
	cd lab && vagrant up --provider=libvirt

lab-test: build
	cd lab && vagrant rsync
	cd lab && vagrant ssh -c 'sudo /vagrant/lab/check.sh'

lab-down:
	cd lab && vagrant halt
