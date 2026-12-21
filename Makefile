.DEFAULT_GOAL := build
BIN := bin/horde
BINDIR ?= $(HOME)/.local/bin
VERSION ?= $(shell git describe --tags --always 2>/dev/null)
COMMIT ?= $(shell git rev-parse --short HEAD)

.PHONY: build install install-only test ship-bin
build:
	@mkdir -p bin && go build -ldflags "-s -w -X github.com/greenclaw/horde/internal/buildinfo.Version=$(VERSION) -X github.com/greenclaw/horde/internal/buildinfo.Commit=$(COMMIT)" -o $(BIN) ./cmd/horde
test:
	@go test -timeout 30m ./...
define COPY
@mkdir -p $(BINDIR)
@tmp=$(BINDIR)/.horde-install.$$$$; \
cp $(BIN) $$tmp && mv -f $$tmp $(BINDIR)/horde || { rm -f $$tmp; exit 1; } && echo "installed: $(BINDIR)/horde"
endef
install: test build
	$(COPY)
# no tests: bin/horde-ship uses it for a commit CI passed on
install-only: build
	$(COPY)
ship-bin:
	@mkdir -p bin && go build -o bin/horde-ship ./scripts/ship
