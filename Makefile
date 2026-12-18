# SimpleNAS build helpers. Run on the development machine (macOS/Linux).
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS  = -s -w -X main.Version=$(VERSION)
HOST    ?= pi@nas.local
INSTALL_ARGS ?=
# sha256sum on Linux, shasum on macOS.
SHA256  := $(shell command -v sha256sum >/dev/null 2>&1 && echo sha256sum || echo "shasum -a 256")
PKG_DIR  = build/pkg/simplenas-$(VERSION)
TARBALL  = build/simplenas_$(VERSION)_linux-arm64.tar.gz
# Plugins carry their own semantic version, independent of the core: the
# "Version" variable in plugins/<id>/main.go, which the manifest reports and
# which names the package. PLUGIN_VERSION=x.y.z overrides it for one build.
PLUGIN_VERSION ?=
PLUGIN_LDFLAGS  = -s -w$(if $(PLUGIN_VERSION), -X main.Version=$(PLUGIN_VERSION),)
PLUGIN_ARCH    ?= arm64

.PHONY: all web backend release test lint deploy mock clean plugins

all: release

## Build the Vue frontend into web/dist (embedded into the binary).
web:
	cd web && npm ci --no-audit --no-fund && npm run build && touch dist/.gitkeep

## Build a native binary for this machine (API testing, macOS/Linux).
backend:
	go build -trimpath -ldflags "$(LDFLAGS)" -o build/simplenas ./cmd/simplenas

## Build the Raspberry Pi binary (linux/arm64) with the frontend embedded and
## the release archive simplenas_<version>_linux-arm64.tar.gz plus SHA256SUMS
## (docs/release.md).
release: web
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o build/simplenas-linux-arm64 ./cmd/simplenas
	@ls -lh build/simplenas-linux-arm64
	rm -rf build/pkg && mkdir -p $(PKG_DIR)/scripts
	install -m 0755 build/simplenas-linux-arm64 $(PKG_DIR)/simplenas
	install -m 0755 install.sh uninstall.sh $(PKG_DIR)/
	install -m 0644 scripts/simplenas.service $(PKG_DIR)/scripts/simplenas.service
	install -m 0644 README.md README.en.md $(PKG_DIR)/
	cp -R docs $(PKG_DIR)/docs
	echo "$(VERSION)" > $(PKG_DIR)/VERSION
	COPYFILE_DISABLE=1 tar --no-xattrs -C build/pkg -czf $(TARBALL) simplenas-$(VERSION)
	rm -rf build/pkg
	cd build && $(SHA256) *.tar.gz > SHA256SUMS
	@ls -lh $(TARBALL) && cat build/SHA256SUMS

## Build a plugin from plugins/<id> as an installable package
## build/simplenas-plugin-<id>_<version>_linux-<arch>.tar.gz plus .sha256
## (docs/plugins.md §7): `make plugin-example`, `make plugin-cloud-sync`,
## `make plugin-clamav`.
## plugin.json is generated from the manifest the binary prints, so package
## and program never disagree. ui/ and README.md are included when present.
plugin-%:
	rm -rf build/plugin-$* && mkdir -p build/plugin-$*/$*/bin build/plugin-$*/native
	go build -trimpath -ldflags "$(PLUGIN_LDFLAGS)" -o build/plugin-$*/native/$* ./plugins/$*
	build/plugin-$*/native/$* manifest > build/plugin-$*/$*/plugin.json
	CGO_ENABLED=0 GOOS=linux GOARCH=$(PLUGIN_ARCH) go build -trimpath -ldflags "$(PLUGIN_LDFLAGS)" -o build/plugin-$*/$*/bin/simplenas-plugin-$* ./plugins/$*
	@if [ -d plugins/$*/ui ]; then cp -R plugins/$*/ui build/plugin-$*/$*/ui; fi
	@if [ -f plugins/$*/README.md ]; then install -m 0644 plugins/$*/README.md build/plugin-$*/$*/README.md; fi
	@v=$$(sed -n 's/^  "version": "\([0-9A-Za-z.+-]*\)",$$/\1/p' build/plugin-$*/$*/plugin.json | head -n 1); \
	test -n "$$v" || { echo "no version in the manifest of $*" >&2; exit 1; }; \
	pkg=simplenas-plugin-$*_$${v}_linux-$(PLUGIN_ARCH).tar.gz; \
	COPYFILE_DISABLE=1 tar --no-xattrs -C build/plugin-$* -czf build/$$pkg $* && \
	(cd build && $(SHA256) $$pkg > $$pkg.sha256) && \
	ls -lh build/$$pkg && cat build/$$pkg.sha256
	rm -rf build/plugin-$*

## All plugins in the repository.
plugins: plugin-example plugin-cloud-sync plugin-clamav

## Go unit tests, frontend type check and (once web/package.json has a "test"
## script) the frontend unit tests.
test:
	go test -count=1 ./...
	bash scripts/test-layout.sh
	bash scripts/test-install.sh
	cd web && npm run typecheck
	@if grep -q '"test":' web/package.json; then cd web && npm test; else echo "web: no test script yet, skipping"; fi

## gofmt, go vet and the shell scripts (bash -n always, shellcheck when installed).
lint:
	gofmt -l ./cmd ./internal ./pkg ./plugins && go vet ./...
	bash -n install.sh
	bash -n uninstall.sh
	bash -n scripts/test-layout.sh
	bash -n scripts/test-install.sh
	@if command -v shellcheck >/dev/null 2>&1; then shellcheck -S warning install.sh uninstall.sh scripts/test-layout.sh scripts/test-install.sh; else echo "shellcheck not installed, skipping"; fi

## Copy the repository to the Pi and run the installer there. On a Pi that
## already runs SimpleNAS install.sh switches to update mode by itself;
## --force lets a rebuilt development version replace the same version.
deploy: release
	rsync -az --delete --exclude node_modules --exclude .git --exclude web/dist ./ $(HOST):~/simplenas/
	ssh -t $(HOST) 'cd ~/simplenas && sudo ./install.sh --force $(INSTALL_ARGS)'

## Serve the built frontend with a mock API on http://localhost:8080.
mock:
	cd web && node mock/server.mjs

clean:
	rm -rf build web/dist/*
	touch web/dist/.gitkeep
