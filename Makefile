GO ?= go
export GOTOOLCHAIN := local
RACE_PACKAGES ?= 1

.PHONY: toolchain fixture build test vet race verify demo lab-test lab-race lab-vet
toolchain:
	@test "$$($(GO) env GOVERSION)" = "go$$(cat .go-version)" || (echo "Install Go $$(cat .go-version)"; exit 1)

build: toolchain
	$(GO) build ./...

fixture: toolchain
	@mkdir -p artifacts
	GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 $(GO) build -trimpath -buildvcs=false -o artifacts/hello.wasm ./labs/fixtures/hello
	GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 $(GO) build -trimpath -buildvcs=false -o artifacts/engine.wasm ./labs/fixtures/engine
	GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 $(GO) build -trimpath -buildvcs=false -o artifacts/function.wasm ./labs/fixtures/function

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

# Root ./... does not traverse the teaching interpreter's separate module.
lab-test: toolchain
	cd labs/wasm-inspect && $(GO) test -count=1 ./...

lab-race: toolchain
	cd labs/wasm-inspect && $(GO) test -race -count=1 -p $(RACE_PACKAGES) ./...

lab-vet: toolchain
	cd labs/wasm-inspect && $(GO) vet ./...
