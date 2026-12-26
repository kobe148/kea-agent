<p align="center"><img src="docs/assets/kea.png" width="144" alt="Kea, a green parrot holding an orange cube"></p>

# Kea · Go Agent Runtime

[中文](README.md) · [Runnable Go example](agent/example_test.go) · [Architecture](docs/architecture.md) · [Validation](docs/validation.md)

Kea is a single Go service for investigations that need verifiable evidence. A model can choose the next permitted read. Go code binds that read to an authorized resource, validates the receipt and decides when to stop. The core loop can also run inside another Go application.

## Try it locally

Use [Go 1.27.5](https://go.dev/dl/). After the initial dependency download, examples run offline with synthetic data. No model credentials are required.

```sh
git clone https://github.com/kobe148/kea-agent.git
cd kea-agent
go run ./cmd/kea demo
```

The page shows 400 cents. The API and ledger each report 200 cents for the same UTC day. The command streams newline-delimited JSON and finishes with `done` and `page_api_gap`. That identifies a discrepancy. The underlying cause remains open.

```sh
go build -o bin/kea ./cmd/kea
./bin/kea demo -list
./bin/kea demo incident
./bin/kea demo code_review
```

| Skill | What the example checks |
| --- | --- |
| `reconcile` | Report, captured page, API and ledger amounts |
| `analytics` | Final daily totals and a host-verified Wasm comparison |
| `incident` | Two roles correlate symptoms and changes, then request approval |
| `redis` | Incomplete cluster slot coverage from one node |
| `websocket` | A slow application echo among five samples |
| `code_review` | A deferred call inside a Go loop, without executing the source |
| `delivery` | Missing required package results in a Go test report |
| `knowledge` | A versioned passage retrieved with sparse vectors |
| `perp_quality` | Progress and freshness of a declared accounting window |
| `perp_reconcile` | A missing funding leg, independently anchored balances and published revisions |
| `perp_position` | Signed lots, peak absolute position and reversals |
| `perp_trader` | Period profit excluding external cash flows |
| `perp_risk` | Pending orders and one local position threshold |
| `perp_latency` | Six aligned timestamps for a single event |

## Open the task console

After building, double-click [Kea.command](Kea.command) on macOS or run the following commands. The launcher prints the console address and leaves your browser untouched. Skip initialization if the launcher has already created the private directory.

```sh
./bin/kea init -dir var-ui -workflow-examples
./bin/kea serve -dir var-ui -workers 2
```

Open the [local console](http://127.0.0.1:8090/) and select `var-ui/owner.token`. Pick a workflow, inspect a node's evidence and download the verified report after it finishes. Keep the token file private. The [desktop guide](docs/desktop.md) explains how the launcher handles restarts and port conflicts.

![Kea workflow console](docs/assets/console.png)

- [Workflows](docs/workflows.md) support dependencies, parallel checks, pause, resume, cancellation and independent approval. Run `./bin/kea workflow -example gap` offline to see four blocked checks and one independent latency check.
- [Offline checks](docs/checks.md) compare paired PC samples and check required Go packages. These commands never start a browser or call a model.
- [Chrome](docs/browser.md) opens a dedicated window with a green **Kea 排查** tab group. Install the unpacked extension and explicitly authorize a single document in the active Chrome profile. Each action requires confirmation.
- [Skill discovery](docs/skills.md) runs locally. Use `./bin/kea skills -show browser` to inspect one manifest. The planner gets only the selected role and allowed actions with bounded context.
- [External reviews](docs/executors.md) are off by default. An operator can authorize one pinned Go file for one trusted CLI. This can send source to a provider and incur charges. Offline container checks run separately.
- [Triggers](docs/triggers.md) accept a single event ID or scheduled UTC timestamp for an operator-defined workflow. An optional delivery credential is scoped to one template and a minimal receipt. Scheduling remains external. See [six finite bot cost comparisons](docs/bots.md) for measured routing usage.
- Read the [security policy](SECURITY.md) and [review notes](docs/security.md) before enabling external tools. `make security` checks committed source and local Git history.

## Read-only perpetuals investigations

```sh
./bin/kea perp
./bin/kea perp -example settled
./bin/kea perp scan -file perp/examples/blocks.jsonl -from 101 -to 105
```

The first example finds a missing funding entry of 0.41 USDC. The second uses a separate corrected fixture. The scanner verifies frame order and shape only. None of these commands require a model, network access or signing keys. Use `-codes` for fixed diagnostic codes or `-json` for private local evidence. See the [export contract](docs/perp.md) and [Codex skill](.agents/skills/kea-perp-check/SKILL.md) in Chinese. The current suite includes 46 labeled cases.

## Test the single-task API

Stop any demo already bound to port 8090 before starting this separate example.

```sh
./bin/kea init -dir var
./bin/kea serve -dir var -addr 127.0.0.1:8090 -workers 2
```

Initialize once. Keep `var` private. It contains credentials and a local SQLite database. From another terminal, follow the [curl walkthrough](docs/walkthrough.md) to submit a task, supply missing fields, resume an SSE stream and inspect a checkpoint. See [operations](docs/operations.md) for approval, replay, metrics and recovery. The detailed guides and business responses are in Chinese.

- [Engine](agent/engine.go) advances one verified step per call. [Registry](agent/registry.go) replays a checkpoint without contacting external tools.
- [Scheduler](internal/control/schedule.go) limits pending work, allocates tenant turns and reserves budget. [Workers](internal/control/worker.go) fence stale completions using versions, attempts and expiring leases.
- [Gateways](docs/gateways.md) support optional structured chat planning, a read-only MCP contract, a Redis node and a dedicated text echo service. Operators choose the endpoints.
- [Validation](docs/validation.md) covers two deterministic routes, a local model, tenant isolation, process crashes, concurrent votes and bounded HTTP bursts. Run `make verify` with Make, Python 3.10+ and a race-capable Go toolchain. Tests with Redis, the Chrome extension, Docker, a local language model and load generation are opt-in.

## Scope

This version targets local development and controlled single-host pilots. A successful vote creates one local ticket. The Wasm interpreter only runs a pinned comparison function. Enterprise identity, live data contracts, distributed scheduling, arbitrary code isolation and production capacity require separate validation. See the [seven-stage roadmap](docs/roadmap.md) and [contributing guide](CONTRIBUTING.md).

Kea is an independent implementation licensed under [Apache-2.0](LICENSE). [Mascot and prompt](docs/assets/README.md).
