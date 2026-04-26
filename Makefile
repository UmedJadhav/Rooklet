GO ?= go
export GOTOOLCHAIN := local
RACE_PACKAGES ?= 1

.PHONY: toolchain fixture build test vet race verify demo lab-test lab-race lab-vet
.PHONY: engine-demo engine-experiment
.PHONY: gateway-demo gateway-experiment
.PHONY: abi-demo abi-fuzz
toolchain:
	@test "$$($(GO) env GOVERSION)" = "go$$(cat .go-version)" || (echo "Install Go $$(cat .go-version)"; exit 1)

build: toolchain
	$(GO) build ./...

fixture: toolchain
	@mkdir -p artifacts
	GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 $(GO) build -trimpath -buildvcs=false -o artifacts/hello.wasm ./labs/fixtures/hello
	GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 $(GO) build -trimpath -buildvcs=false -o artifacts/engine.wasm ./labs/fixtures/engine
	GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 $(GO) build -trimpath -buildvcs=false -o artifacts/function.wasm ./labs/fixtures/function
	GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 $(GO) build -trimpath -buildvcs=false -o artifacts/performance.wasm ./labs/fixtures/performance
	GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 $(GO) build -trimpath -buildvcs=false -o artifacts/model.wasm ./labs/fixtures/model

test: fixture lab-test
	$(GO) test -count=1 ./...

vet: toolchain lab-vet
	$(GO) vet ./...

race: fixture lab-race
	$(GO) test -race -count=1 -p $(RACE_PACKAGES) ./...

verify: build test vet race
	$(GO) mod verify
	@test -z "$$(gofmt -l abi internal labs sdk)"

demo: fixture
	$(GO) run ./labs/hello -wasm artifacts/hello.wasm

engine-demo: fixture
	$(GO) run ./labs/engine -trials 1 -soak 20 -command-soak 10

engine-experiment: fixture
	$(GO) run ./labs/engine -trials 5 -soak 1000 -command-soak 100 -commit "$$(git rev-parse HEAD)"

# Phase 3: original protocol failure lab plus production ABI round-trip.
abi-demo: fixture
	$(GO) run ./labs/legacy-abi
	$(GO) run ./labs/function

abi-fuzz: toolchain
	$(GO) test ./abi -run '^$$' -fuzz '^FuzzFrames$$' -fuzztime 5s -parallel 2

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

# Root ./... does not traverse the teaching interpreter's separate module.
lab-test: toolchain
	cd labs/wasm-inspect && $(GO) test -count=1 ./...

lab-race: toolchain
	cd labs/wasm-inspect && $(GO) test -race -count=1 -p $(RACE_PACKAGES) ./...

lab-vet: toolchain
	cd labs/wasm-inspect && $(GO) vet ./...
