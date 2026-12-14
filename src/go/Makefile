CMDS := $(notdir $(shell go list ./cmd/...))
BUILD_TARGETS = $(addprefix build-,$(CMDS))
BIN_DIR = ../../bin
GOLANGCI_LINT_VERSION = v2.16.0

default: build
.PHONY: default

cmds:
	@for cmd in $(CMDS); do\
		echo $$cmd;\
	done
.PHONY: cmds

build-%:
	@echo ">> Building $*"
	@go build -o $(BIN_DIR)/$* ./cmd/$*
# build-% is a pattern rule, and make skips pattern rules for .PHONY targets,
# so $(BUILD_TARGETS) must not be marked phony. No files by those names exist.

build: $(BUILD_TARGETS)
.PHONY: build

test:
	@echo ">> Running tests..."
	@go test ./...
.PHONY: test

vet:
	@echo ">> Running go vet..."
	@go vet ./...
.PHONY: vet

lint-install:
	@if command -v brew >/dev/null 2>&1; then \
		brew install golangci-lint; \
	else \
		go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION); \
	fi
.PHONY: lint-install

lint:
	@echo ">> Running golangci-lint..."
	@golangci-lint version
	@golangci-lint run ./...
.PHONY: lint

# Removes the binaries built from cmd/*, leaving anything else in bin/ alone.
clean:
	@rm -f $(addprefix $(BIN_DIR)/,$(CMDS))
.PHONY: clean
