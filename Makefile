# Every target is explicit. Local verification never provisions a cloud model.
GO ?= go
PYTHON ?= python3
export GOMAXPROCS ?= 4
PARALLEL ?= 4
# Only compile source packages. A state directory can contain untrusted Go exports.
SOURCES := agent adapters cmd docs/assets gateway internal perp sandbox skills
PACKAGES := $(addprefix ./,$(addsuffix /...,$(SOURCES)))

.PHONY: build test check eval e2e verify redis load sandbox chrome pc-check security chrome-isolated pc-check-isolated

build:
	$(GO) build -p $(PARALLEL) -trimpath -o bin/kea ./cmd/kea

test:
	$(GO) test -p $(PARALLEL) -count=1 $(PACKAGES)

check:
	@files="$$(gofmt -l $(SOURCES))"; \
		if [ -n "$$files" ]; then printf 'Run gofmt on\n%s\n' "$$files"; exit 1; fi
	$(GO) mod verify
	$(GO) vet -p $(PARALLEL) $(PACKAGES)
	$(GO) test -p $(PARALLEL) -race -count=1 $(PACKAGES)

eval: build
	./bin/kea eval
	./bin/kea eval -reverse

e2e: build
	$(PYTHON) -B scripts/checks.py ./bin/kea
	$(PYTHON) -B scripts/scenarios.py ./bin/kea
	$(PYTHON) -B scripts/tenants.py ./bin/kea
	$(PYTHON) -B scripts/restart.py ./bin/kea
	$(PYTHON) -B scripts/inflight.py ./bin/kea
	$(PYTHON) -B scripts/perp.py ./bin/kea
	$(PYTHON) -B scripts/workflows.py ./bin/kea
	$(PYTHON) -B scripts/executors.py ./bin/kea
	$(PYTHON) -B scripts/triggers.py ./bin/kea

verify: check eval e2e

# Audit only the committed snapshot. See SECURITY.md for optional tools.
security:
	sh scripts/security.sh

# Variable assignments in a parent's MAKEFLAGS look like command-line
# arguments to GNU Make. Never use those variables as launch consent.
chrome pc-check:
	@echo "No browser started. Use the connected extension or run 'make verify' offline. See docs/browser.md." >&2
	@exit 2

# Standalone browser tests require selecting a separate, explicit goal.
chrome-isolated: build
	node scripts/tab-protocol.mjs
	node scripts/chrome.cjs --isolated-browser

# Opt-in Go WebSocket server and isolated headless browser. See docs/checks.md.
pc-check-isolated: build
	$(GO) test -p 1 -count=1 -tags=pc_e2e -run '^TestPCReplay$$' -v ./cmd/kea -args -isolated-browser

# Opt in separately to a disposable container or finite localhost load.
sandbox:
	$(PYTHON) -B scripts/sandbox.py --verify

redis:
	sh scripts/redis-cluster.sh

load: build
	$(PYTHON) -B scripts/load.py ./bin/kea 128
	$(PYTHON) -B scripts/load.py ./bin/kea 1024
