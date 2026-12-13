CMDS = $(notdir $(shell go list ./cmd/...))
BUILD_TARGETS = $(addprefix build-,$(CMDS))

default: build

cmds:
	@for cmd in ${CMDS}; do\
		echo $$cmd;\
	done

build-%:
	@echo ">> Building $*"
	@go build -o ../../bash/scripts/$* ./cmd/$*

build: $(BUILD_TARGETS)
.PHONY: build


# Without Homebrew: go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest
lint-install:
	@brew install golangci-lint
.PHONY: lint-install

lint:
	@echo ">> Running golangci-lint..."
	@golangci-lint version
	@golangci-lint run ./...
.PHONY: lint
