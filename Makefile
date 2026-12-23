# Every target is explicit. Local verification never provisions a cloud model.
GO ?= go
PYTHON ?= python3
export GOMAXPROCS ?= 4
PARALLEL ?= 4

.PHONY: build test check eval e2e verify redis load sandbox

build:
	$(GO) build -p $(PARALLEL) -trimpath -o bin/kea ./cmd/kea

test:
	$(GO) test -p $(PARALLEL) -count=1 ./...

check:
	@files="$$(gofmt -l agent adapters cmd gateway internal perp sandbox skills)"; \
		if [ -n "$$files" ]; then printf 'Run gofmt on\n%s\n' "$$files"; exit 1; fi
	$(GO) mod verify
	$(GO) vet -p $(PARALLEL) ./...
	$(GO) test -p $(PARALLEL) -race -count=1 ./...

eval: build
	./bin/kea eval
	./bin/kea eval -reverse

e2e: build
	$(PYTHON) -B scripts/scenarios.py ./bin/kea
	$(PYTHON) -B scripts/tenants.py ./bin/kea
	$(PYTHON) -B scripts/restart.py ./bin/kea
	$(PYTHON) -B scripts/inflight.py ./bin/kea
	$(PYTHON) -B scripts/perp.py ./bin/kea
	$(PYTHON) -B scripts/workflows.py ./bin/kea
	$(PYTHON) -B scripts/executors.py ./bin/kea

verify: check eval e2e

# Opt in separately to a disposable container or finite localhost load.
sandbox:
	$(PYTHON) -B scripts/sandbox.py --verify

redis:
	sh scripts/redis-cluster.sh

load: build
	$(PYTHON) -B scripts/load.py ./bin/kea 128
	$(PYTHON) -B scripts/load.py ./bin/kea 1024
