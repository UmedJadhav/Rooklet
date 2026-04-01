GO ?= go
export GOTOOLCHAIN := local
RACE_PACKAGES ?= 1

.PHONY: toolchain build test vet race verify
toolchain:
	@test "$$($(GO) env GOVERSION)" = "go$$(cat .go-version)" || (echo "Install Go $$(cat .go-version)"; exit 1)

build: toolchain
	$(GO) build ./...

test: toolchain
	$(GO) test -count=1 ./...

vet: toolchain
	$(GO) vet ./...

race: toolchain
	$(GO) test -race -count=1 -p $(RACE_PACKAGES) ./...

verify: build test vet race
	$(GO) mod verify
	@test -z "$$(gofmt -l internal)"
