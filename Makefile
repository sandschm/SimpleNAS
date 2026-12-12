# SimpleNAS build helpers. Run on the development machine (macOS/Linux).
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS  = -s -w -X main.Version=$(VERSION)
HOST    ?= pi@nas.local
INSTALL_ARGS ?=

.PHONY: all web backend release test lint deploy mock clean

all: release

## Build the Vue frontend into web/dist (embedded into the binary).
web:
	cd web && npm ci --no-audit --no-fund && npm run build && touch dist/.gitkeep

## Build a native binary for this machine (API testing, macOS/Linux).
backend:
	go build -trimpath -ldflags "$(LDFLAGS)" -o build/simplenas ./cmd/simplenas

## Build the Raspberry Pi binary (linux/arm64) with the frontend embedded.
release: web
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o build/simplenas-linux-arm64 ./cmd/simplenas
	@ls -lh build/simplenas-linux-arm64

## Go unit tests and frontend type check.
test:
	go test ./...
	cd web && npm run typecheck

lint:
	gofmt -l ./cmd ./internal ./web && go vet ./...

## Copy the repository to the Pi and run the installer there.
deploy: release
	rsync -az --delete --exclude node_modules --exclude .git --exclude web/dist ./ $(HOST):~/simplenas/
	ssh -t $(HOST) 'cd ~/simplenas && sudo ./install.sh $(INSTALL_ARGS)'

## Serve the built frontend with a mock API on http://localhost:8080.
mock:
	cd web && node mock/server.mjs

clean:
	rm -rf build web/dist/*
	touch web/dist/.gitkeep
