.PHONY: build test test-race vet merge-vet merge-test-race fmt fmt-check staticcheck ci golden help

build: ## Build every package and the example plugin
	go build ./...

test: ## Run all tests
	go test ./... -count=1
	cd merge/mergetest && GOWORK=off go test ./... -count=1

test-race: ## Run all tests with the race detector
	go test ./... -race -count=1

vet: ## Run go vet
	go vet ./...

# merge/mergetest is a module of its own and needs a newer Go than the SDK.
merge-vet: ## Run go vet on the merge tests
	cd merge/mergetest && GOWORK=off go vet ./...

merge-test-race: ## Run the merge tests with the race detector
	cd merge/mergetest && GOWORK=off go test ./... -race -short -count=1

fmt: ## Format the code
	gofmt -w .

fmt-check: ## Fail when any file is not gofmt-formatted
	@out="$$(gofmt -l .)"; if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

STATICCHECK_VERSION := v0.8.2

staticcheck: ## Run staticcheck (pinned version)
	go run honnef.co/go/tools/cmd/staticcheck@$(STATICCHECK_VERSION) ./...

ci: build fmt-check vet merge-vet staticcheck test-race merge-test-race ## Everything the CI workflow runs

golden: ## Rewrite the example plugin's golden scenes after a change that is meant
	UPDATE_GOLDEN=1 go test ./example/acme -count=1

help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-14s\033[0m %s\n", $$1, $$2}'
