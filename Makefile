BIN := pi-sup
PKG := ./cmd/pi-sup
DIST := dist
# A release names its version explicitly; a plain build takes the tag it sits on.
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

build:
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/$(BIN) $(PKG)

test:
	CGO_ENABLED=0 go test ./...

vet:
	go vet ./...

fmt:
	test -z "$$(gofmt -l .)" || { gofmt -l .; echo "gofmt needed (run: make fix)"; exit 1; }

fix:
	gofmt -w .

# Cross-compile the targets the release uses (make release does all six).
arch:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/$(BIN)-linux-arm64 $(PKG)
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/$(BIN)-windows-amd64.exe $(PKG)
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/$(BIN)-darwin-arm64 $(PKG)

# -race needs cgo; the shipped binaries are still CGO_ENABLED=0.
race:
	CGO_ENABLED=1 go test -race -count=1 ./...

ci: fmt vet test build arch

vuln:
	govulncheck ./...

install: ci
	install -Dm755 bin/$(BIN) $(HOME)/.local/bin/$(BIN)

# Live check against the real pi on this box (not part of ci: it costs a model turn and
# needs a configured provider).
smoke: build
	./scripts/smoke.sh

# Release artifacts: one static binary per target plus checksums, ready for `gh release create`.
#   make release VERSION=v0.1.0
release:
	@case "$(VERSION)" in v[0-9]*) ;; *) echo "VERSION is required: make release VERSION=v0.2.0" >&2; exit 1;; esac
	rm -rf $(DIST)
	mkdir -p $(DIST)
	@set -e; for target in linux/amd64 linux/arm64 windows/amd64 windows/arm64 darwin/amd64 darwin/arm64; do \
		os=$${target%/*}; arch=$${target#*/}; ext=""; \
		[ "$$os" = windows ] && ext=.exe; \
		out=$(DIST)/$(BIN)-$(VERSION)-$$os-$$arch$$ext; \
		echo "building $$out"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags '$(LDFLAGS)' -o $$out $(PKG); \
	done
	cd $(DIST) && sha256sum $(BIN)-* > SHA256SUMS
	@ls -l $(DIST)

.PHONY: build test vet fmt fix arch ci race vuln install smoke release
