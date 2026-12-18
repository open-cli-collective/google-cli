VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null || echo "unknown")
DATE := $(shell date -u '+%Y-%m-%dT%H:%M:%SZ')
LDFLAGS := -ldflags "-s -w \
	-X github.com/open-cli-collective/google-cli/internal/version.Version=$(VERSION) \
	-X github.com/open-cli-collective/google-cli/internal/version.Commit=$(COMMIT) \
	-X github.com/open-cli-collective/google-cli/internal/version.Date=$(DATE)"

export GOFLAGS := -tags=keyring_no1password,keyring_nopassage

.PHONY: build test test-cover test-cover-check lint fmt tidy check install

# sign-local(path,binary): on macOS outside CI, sign a local build with the
# developer's Apple Development certificate under the release identifier, so
# Keychain access by the binary itself keeps its grant across rebuilds.
# Skipped silently in CI, off macOS, or with LOCAL_CODESIGN=0; warns and keeps
# the build with no certificate or when codesign fails; fails on a missing
# binary. LOCAL_CODESIGN_IDENTITY picks a certificate by name or SHA-1.
# A signed build inherits earlier Keychain grants: build unreviewed code with
# `go build` and only the keyring tags the repo guide names, never flags taken
# from that branch's Makefile, which may also ignore LOCAL_CODESIGN=0.
# See cli-common docs/distribution.md.
define sign-local
@[ -f "$(1)" ] || { echo "error: $(1) not found; fix the path passed to sign-local" >&2; exit 1; }; \
if [ "$$(uname -s)" = Darwin ] && [ -z "$${CI:-}" ] && [ "$${LOCAL_CODESIGN:-1}" != 0 ]; then \
	id="$${LOCAL_CODESIGN_IDENTITY:-$$(security find-identity -v -p codesigning 2>/dev/null | awk '/"Apple Development: /{print $$2; exit}')}"; \
	if [ -z "$$id" ]; then echo "note: $(2) left ad-hoc signed (no Apple Development certificate)" >&2; \
	elif out=$$(codesign --force --timestamp=none --sign "$$id" --identifier "org.open-cli-collective.$(2)" "$(1)" 2>&1); then echo "signed $(2) as org.open-cli-collective.$(2)"; \
	else printf 'warning: could not sign %s, so macOS will ask for Keychain access again:\n%s\n' "$(2)" "$$out" >&2; fi; \
fi
endef

build:
	go build $(LDFLAGS) -o bin/gro ./cmd/gro
	$(call sign-local,bin/gro,gro)
	go build $(LDFLAGS) -o bin/grw ./cmd/grw
	$(call sign-local,bin/grw,grw)

test:
	go test -race ./...

test-cover:
	go test -race -coverprofile=coverage.out ./...
	go tool cover -html=coverage.out -o coverage.html

test-cover-check:
	@go test -race -coverprofile=coverage.out ./... > /dev/null 2>&1
	@total=$$(go tool cover -func=coverage.out | grep '^total:' | awk '{print $$3}' | tr -d '%'); \
	threshold=60; \
	echo "Total coverage: $${total}% (threshold: $${threshold}%)"; \
	if [ $$(echo "$$total < $$threshold" | bc) -eq 1 ]; then \
		echo "FAIL: coverage below threshold"; exit 1; \
	fi

lint:
	golangci-lint run ./...

fmt:
	go fmt ./...
	goimports -local github.com/open-cli-collective/google-cli -w .

tidy:
	go mod tidy
	git diff --exit-code go.mod go.sum

check: tidy lint test build

install: build
	install -m 755 bin/gro bin/grw /usr/local/bin/
