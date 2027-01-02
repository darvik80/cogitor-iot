.PHONY: web build build-linux run gen-mqtt-tls deb test vet web-check check

VERSION  ?= $(shell cat version.txt 2>/dev/null || echo dev)
COMMIT   := $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
LDFLAGS  := -s -w -X main.Version=$(VERSION) -X main.Commit=$(COMMIT)

web:
	cd web && npm ci && npm run build

build: web
	go build -ldflags="$(LDFLAGS)" -o bin/cogitor-iot.exe ./cmd/cogitor-iot

# Static binary for Cogitor VPS systemd (iot.cogitor.dev)
build-linux: web
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="$(LDFLAGS)" -o bin/cogitor-iot ./cmd/cogitor-iot

run: build
	./bin/cogitor-iot.exe

# Generate self-signed TLS certificates for MQTT broker (requires openssl)
# Usage: make gen-mqtt-tls [DIR=./certs/mqtt] [CN=iot.local]
DIR ?= ./certs/mqtt
CN ?= iot.local
gen-mqtt-tls:
	@bash scripts/gen-mqtt-tls.sh "$(DIR)" "$(CN)"

# Build .deb package (run from WSL or Linux)
deb:
	@bash deb/build.sh "$(VERSION)"

# ── Gates run by .gitea/workflows/ci.yml — keep them identical here ──────
# Unit tests only: no hardware, no network, no running platform.
test:
	go test ./...

vet:
	go vet ./...

# Dashboard: oxlint, node --test unit tests, then the production build.
web-check:
	cd web && npm ci && npm run lint && npm test && npm run build

# Whole-repo check: what a push or a merge request has to pass. Dashboard first,
# because internal/webui embeds its output and the Go targets cannot compile
# against a clean tree without it.
check: web-check vet test
