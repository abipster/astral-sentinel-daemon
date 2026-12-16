# Astral Sentinel build targets. Run `make help` for the list.

GO            ?= go
GOLANGCI_LINT ?= golangci-lint
BIN_DIR       ?= bin

# The NVML bindings use cgo, so every build links with a C compiler (gcc).
export CGO_ENABLED := 1

COMMANDS := astral-sentineld astral-sentinelctl

.DEFAULT_GOAL := help

.PHONY: help
help: ## List the targets
	@grep -E '^[a-zA-Z_-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-15s %s\n", $$1, $$2}'

.PHONY: all
all: lint test build check-examples ## Lint, test, build and check the examples

.PHONY: build
build: $(addprefix $(BIN_DIR)/,$(COMMANDS)) ## Build both commands into bin/ (cgo)

$(BIN_DIR)/%: FORCE
	$(GO) build -trimpath -o $@ ./cmd/$*

.PHONY: test
test: ## Run the unit tests with the race detector
	$(GO) test -race -count=1 ./...

.PHONY: check-examples
check-examples: $(BIN_DIR)/astral-sentineld ## Validate the example configs with the check command
	@# The examples name these variables for their secrets; check needs them set.
	@for f in examples/*.yaml; do \
		KUMA_PUSH_URL=example TG_TOKEN=example TG_CHAT=example \
			$(BIN_DIR)/astral-sentineld check $$f || exit 1; \
	done

.PHONY: lint
lint: ## Run golangci-lint
	$(GOLANGCI_LINT) run ./...

.PHONY: fmt
fmt: ## Format the code
	$(GOLANGCI_LINT) fmt ./...

.PHONY: tidy
tidy: ## Tidy go.mod and go.sum
	$(GO) mod tidy

.PHONY: clean
clean: ## Remove build output
	rm -rf $(BIN_DIR)

.PHONY: FORCE
FORCE:
