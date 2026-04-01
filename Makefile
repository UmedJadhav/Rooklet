GO ?= go
export GOTOOLCHAIN := local
RACE_PACKAGES ?= 1

.PHONY: toolchain verify
toolchain:
	@test "$$($(GO) env GOVERSION)" = "go$$(cat .go-version)" || (echo "Install Go $$(cat .go-version)"; exit 1)

# At this stage there are no packages. Later lessons add build/test targets.
verify: toolchain
	$(GO) mod verify
