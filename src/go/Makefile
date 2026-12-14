# Every directory under cmd/ is a command. Found with a glob rather than
# `go list`, so make doesn't start go on every run (or need it for clean).
CMDS := $(sort $(patsubst cmd/%/,%,$(wildcard cmd/*/)))
BUILD_TARGETS = $(addprefix build-,$(CMDS))
BIN_DIR = ../../bin
# -trimpath keeps local file paths (e.g. the home dir) out of the binaries,
# -s -w drops the symbol table and DWARF debug info to make them smaller.
BUILD_FLAGS = -trimpath -ldflags='-s -w'

default: build
.PHONY: default

cmds:
	@for cmd in $(CMDS); do\
		echo $$cmd;\
	done
.PHONY: cmds

build-%:
	@echo ">> Building $*"
	@go build $(BUILD_FLAGS) -o $(BIN_DIR)/$* ./cmd/$*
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

# Installs the latest release, from Homebrew when it's available.
lint-install:
	@if command -v brew >/dev/null 2>&1; then \
		brew install golangci-lint; \
	else \
		go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest; \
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
