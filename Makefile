.PHONY: lint test build api

lint:
	golangci-lint run ./...

test:
	go test ./...

build:
	@for d in cmd/*/; do go build -trimpath -o bin/$$(basename $$d) ./$$d || exit 1; done

api:
	go generate ./internal/agent/api/...
