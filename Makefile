.DEFAULT_GOAL := build
BIN := bin/horde
BINDIR ?= $(HOME)/.local/bin
VERSION ?= $(shell git describe --tags --always 2>/dev/null)
COMMIT ?= $(shell git rev-parse --short HEAD)

.PHONY: build install install-only test test-full ship-bin
build:
	@mkdir -p bin && go build -ldflags "-s -w -X github.com/greenclaw/horde/internal/buildinfo.Version=$(VERSION) -X github.com/greenclaw/horde/internal/buildinfo.Commit=$(COMMIT)" -o $(BIN) ./cmd/horde
test:
	@go test -timeout 30m ./...
# test-full: every test, and none skipped but the two opt-in HORDE_LIVE_* ones. bin/horde-ship runs it before a merge, and
# ci-macos.yml after it. Silent on a pass; else the failed and skipped tests with their output, never the whole log.
# The awk program reads the go test -v log: rc is go test's exit code, buf the output of each unfinished test, loose what
# go prints outside a package (compile errors).
define TEST_FULL_AWK
/^=== (RUN|CONT|NAME) / { cur = $$3; inpkg = 1; ran = 1; next }
/^=== PAUSE / { cur = ""; next }
match($$0, /--- (PASS|FAIL|SKIP): [^ ]+ \(/) {
	split(substr($$0, RSTART), f, " ")
	if (f[2] == "SKIP:" && f[3] !~ /^(TestLiveEscalation|TestLiveReviewerSchema)$$/) { skipped = 1; out = out buf[f[3]] $$0 "\n" }
	if (f[2] == "FAIL:") out = out buf[f[3]] $$0 "\n"
	delete buf[f[3]]; cur = ""; next
}
/^(ok  |FAIL|\?   )\t/ {
	if (/^FAIL/) { for (t in buf) out = out buf[t]; out = out pkg $$0 "\n" }
	for (t in buf) delete buf[t]
	pkg = cur = ""; inpkg = 0; next
}
cur != "" { buf[cur] = buf[cur] $$0 "\n"; next }
inpkg { pkg = pkg $$0 "\n"; next }
{ loose = loose $$0 "\n" }
END {
	if (rc == 0 && ran && !skipped) exit 0
	printf "%s%s", loose, out
	if (rc != 0) print "test-full: go test failed (exit " rc ")"
	if (skipped) print "test-full: a test was skipped (only the opt-in HORDE_LIVE_* tests may skip)"
	if (!ran) print "test-full: no test ran"
	exit 1
}
endef
# The tests run in the machine's queue of heavy runs when the program heavy is there (heavy <label> -- <command>): this one
# is alone then and takes up to 12 processes for a package that splits its tests (testkit.Main). Only the command that
# heavy starts creates the log, so without it heavy itself failed; what heavy says goes to the terminal.
test-full: export AWK_PROG = $(TEST_FULL_AWK)
test-full: export RUN_TESTS = exec go test -timeout 30m -v ./... >"$$LOG" 2>&1
test-full:
	@dir=$$(mktemp -d) || exit 1; trap 'rm -rf "$$dir"' EXIT; export LOG="$$dir/log"; \
	cpus=$$(getconf _NPROCESSORS_ONLN); [ "$$cpus" -le 12 ] || cpus=12; \
	export HORDE_TEST_PROCS="$${HORDE_TEST_PROCS:-$$cpus}"; \
	if command -v heavy >/dev/null; then heavy tests -- sh -c "$$RUN_TESTS"; else sh -c "$$RUN_TESTS"; fi; rc=$$?; \
	[ -e "$$LOG" ] || { echo "test-full: heavy did not start the tests (exit $$rc)"; exit 1; }; \
	LC_ALL=C awk -v rc=$$rc "$$AWK_PROG" "$$LOG"
define COPY
@mkdir -p $(BINDIR)
@tmp=$(BINDIR)/.horde-install.$$$$; \
cp $(BIN) $$tmp && mv -f $$tmp $(BINDIR)/horde || { rm -f $$tmp; exit 1; } && echo "installed: $(BINDIR)/horde"
endef
install: test build
	$(COPY)
	@echo "the delegate skill is refreshed by: horde install"
# no tests: bin/horde-ship uses it for a commit whose files it has tested
install-only: build
	$(COPY)
ship-bin:
	@mkdir -p bin && go build -o bin/horde-ship ./scripts/ship
