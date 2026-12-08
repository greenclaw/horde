.DEFAULT_GOAL := build
BIN := bin/horde
BINDIR ?= $(HOME)/.local/bin
VERSION ?= $(shell git describe --tags --always 2>/dev/null)
COMMIT ?= $(shell git rev-parse --short HEAD)

.PHONY: build install test ship-bin
build:
	@mkdir -p bin && go build -ldflags "-s -w -X horde/internal/horde.version=$(VERSION) -X horde/internal/horde.commit=$(COMMIT)" -o $(BIN) ./cmd/horde
test:
	@go test ./...
install: test build
	@mkdir -p $(BINDIR)
	@tmp=$(BINDIR)/.horde-install.$$$$; \
	cp $(BIN) $$tmp && mv -f $$tmp $(BINDIR)/horde || { rm -f $$tmp; exit 1; } && echo "installed: $(BINDIR)/horde"
ship-bin:
	@mkdir -p bin && go build -o bin/horde-ship ./scripts/ship
