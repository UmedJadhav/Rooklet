GO ?= go
export GOTOOLCHAIN := local
# Several packages compile source-built Wasm under the race detector. Run
# packages serially so unrelated compiler work does not consume guest budgets.
# This retains race instrumentation and each test's internal concurrency.
RACE_PACKAGES ?= 1

# Product source only: local output/ may contain mixed-package review snippets.
# The nested teaching module is verified explicitly through lab-* targets.
PACKAGES := ./cmd/... ./internal/... ./abi/... ./sdk/... ./labs/...

.PHONY: toolchain fixture build test race vet verify demo lab-test lab-race lab-vet lab-demo lab-fixtures engine-demo engine-experiment engine-fixtures

toolchain:
	@test "$$($(GO) env GOVERSION)" = "go$$(cat .go-version)" || (echo "Install Go $$(cat .go-version); see docs/SETUP.md"; exit 1)

fixture: toolchain
	@mkdir -p artifacts
	GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 $(GO) build -trimpath -buildvcs=false -o artifacts/hello.wasm ./labs/fixtures/hello
	GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 $(GO) build -trimpath -buildvcs=false -o artifacts/engine.wasm ./labs/fixtures/engine
	GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 $(GO) build -trimpath -buildvcs=false -o artifacts/function.wasm ./labs/fixtures/function
	GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 $(GO) build -trimpath -buildvcs=false -o artifacts/performance.wasm ./labs/fixtures/performance
	GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 $(GO) build -trimpath -buildvcs=false -o artifacts/model.wasm ./labs/fixtures/model

build: toolchain
	@mkdir -p bin
	$(GO) build -trimpath -o bin/ ./cmd/...

test: fixture lab-test
	$(GO) test -count=1 $(PACKAGES)

race: fixture lab-race
	$(GO) test -race -count=1 -p $(RACE_PACKAGES) $(PACKAGES)

vet: toolchain lab-vet
	$(GO) vet $(PACKAGES)

verify: build test vet race
	@test -z "$$(gofmt -l cmd internal labs abi sdk)"

demo: fixture lab-demo engine-demo abi-demo actor-demo gateway-demo
	$(GO) run ./cmd/rooklet doctor
	$(GO) run ./cmd/rooklet inspect artifacts/hello.wasm
	$(GO) run ./labs/hello -wasm artifacts/hello.wasm

# Nested modules are excluded from root ./...; include the lab explicitly.
lab-test: toolchain
	cd labs/wasm-inspect && $(GO) test -count=1 ./...

lab-race: toolchain
	cd labs/wasm-inspect && $(GO) test -race -count=1 -p $(RACE_PACKAGES) ./...

lab-vet: toolchain
	cd labs/wasm-inspect && $(GO) vet ./...

lab-demo: toolchain
	cd labs/wasm-inspect && $(GO) run ./cmd/wasm-inspect demo

lab-fixtures:
	WAT2WASM="$${WAT2WASM:-$$(./scripts/phase01-wabt.sh)}" ./labs/wasm-inspect/assemble.sh

# Phase 2: a short reproducible demo and a larger fixed-host experiment.
engine-demo: fixture
	$(GO) run ./labs/engine -trials 1 -soak 20 -command-soak 10

engine-experiment: fixture
	$(GO) run ./labs/engine -trials 5 -soak 1000 -command-soak 100 -commit "$$(git rev-parse HEAD)"

engine-fixtures:
	WAT2WASM="$${WAT2WASM:-$$(./scripts/phase01-wabt.sh)}" ./internal/engine/assemble.sh

# Phase 3: original protocol failure lab plus production ABI round-trip.
.PHONY: abi-demo abi-fuzz
abi-demo: fixture
	$(GO) run ./labs/legacy-abi
	$(GO) run ./labs/function

abi-fuzz: toolchain
	$(GO) test ./abi -run '^$$' -fuzz '^FuzzFrames$$' -fuzztime 5s -parallel 2

# Phase 4: real loopback HTTP + source-built Wasm and bounded local actors.
.PHONY: actor-demo gateway-demo gateway-experiment
actor-demo:
	$(GO) run ./labs/actors

gateway-demo: fixture
	$(GO) run ./labs/gateway

gateway-experiment: fixture
	$(GO) run ./labs/gateway -trials 5 -commit "$$(git rev-parse HEAD)"

# Phase 5: metadata/object checks run locally; hard validator evidence needs Linux.
.PHONY: control-test control-linux
control-test:
	$(GO) test -race ./internal/control ./internal/blob ./internal/validator

control-linux: fixture
	./scripts/phase05-linux.sh
