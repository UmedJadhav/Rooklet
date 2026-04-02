GO ?= go
export GOTOOLCHAIN := local
RACE_PACKAGES ?= 1

.PHONY: toolchain fixture build test vet race verify demo
toolchain:
	@test "$$($(GO) env GOVERSION)" = "go$$(cat .go-version)" || (echo "Install Go $$(cat .go-version)"; exit 1)

build: toolchain
	$(GO) build ./...

fixture: toolchain
	@mkdir -p artifacts
	GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 $(GO) build -trimpath -buildvcs=false -o artifacts/hello.wasm ./labs/fixtures/hello

test: fixture
	$(GO) test -count=1 ./...

vet: toolchain
	$(GO) vet ./...

race: fixture
	$(GO) test -race -count=1 -p $(RACE_PACKAGES) ./...

verify: build test vet race
	$(GO) mod verify
	@test -z "$$(gofmt -l internal labs)"

demo: fixture
	$(GO) run ./labs/hello -wasm artifacts/hello.wasm
