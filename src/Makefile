default: build
.PHONY: default

build-go:
	@$(MAKE) -C go
.PHONY: build-go

build-go-%:
	@$(MAKE) -C go build-$*

build: build-go
.PHONY: build

test:
	@$(MAKE) -C go test
.PHONY: test
