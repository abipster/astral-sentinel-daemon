# Astral Sentinel build targets. Run `make help` for the list.

GO            ?= go
GOLANGCI_LINT ?= golangci-lint
BIN_DIR       ?= bin

# The NVML bindings use cgo, so every build links with a C compiler (gcc).
export CGO_ENABLED := 1

COMMANDS := astral-sentineld astral-sentinelctl

# Install paths. Fixed, because the unit hardcodes them: only DESTDIR is
# configurable, and it is prepended to each path.
DESTDIR     ?=
BIN_INSTALL := /usr/local/bin
UNIT_DIR    := /etc/systemd/system
CONF_DIR    := /etc/astral-sentinel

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

.PHONY: install
install: build ## Install binaries, unit and config (DESTDIR honoured; keeps existing config and env)
	@# mkdir -p creates missing directories and leaves existing modes alone.
	mkdir -p "$(DESTDIR)$(BIN_INSTALL)" "$(DESTDIR)$(UNIT_DIR)" "$(DESTDIR)$(CONF_DIR)"
	install -m 0755 "$(BIN_DIR)/astral-sentineld" "$(BIN_DIR)/astral-sentinelctl" "$(DESTDIR)$(BIN_INSTALL)/"
	install -m 0644 deploy/systemd/astral-sentineld.service "$(DESTDIR)$(UNIT_DIR)/"
	install -m 0644 deploy/env/astral-sentinel.env.example "$(DESTDIR)$(CONF_DIR)/env.example"
	@# Config and env are installed only when absent, so a reinstall keeps operator edits.
	[ -e "$(DESTDIR)$(CONF_DIR)/astral-sentinel.yaml" ] || install -m 0644 examples/astral-sentinel.yaml "$(DESTDIR)$(CONF_DIR)/astral-sentinel.yaml"
	[ -e "$(DESTDIR)$(CONF_DIR)/env" ] || install -m 0600 deploy/env/astral-sentinel.env.example "$(DESTDIR)$(CONF_DIR)/env"

.PHONY: uninstall
uninstall: ## Remove the binaries and unit (PURGE=1 also removes /etc/astral-sentinel: config and secrets)
	@echo "If the unit runs, stop and disable it first: systemctl disable --now astral-sentineld"
	rm -f "$(DESTDIR)$(BIN_INSTALL)/astral-sentineld" "$(DESTDIR)$(BIN_INSTALL)/astral-sentinelctl" "$(DESTDIR)$(UNIT_DIR)/astral-sentineld.service"
	@if [ "$(PURGE)" = 1 ]; then \
		rm -rf "$(DESTDIR)$(CONF_DIR)" && echo "removed $(DESTDIR)$(CONF_DIR) (PURGE=1)"; \
	else \
		echo "kept $(DESTDIR)$(CONF_DIR): it holds the config and the secrets (PURGE=1 removes it)"; \
	fi

.PHONY: check-install
check-install: ## Test install and uninstall under a temporary DESTDIR (REQUIRE_SYSTEMD=1 makes systemd-analyze mandatory)
	sh scripts/check-install.sh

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
