.PHONY: lint format test build

format:
	cd server && go fmt ./...

lint:
	cd server && test -z "$$(gofmt -l .)" && go vet ./...
	cd frontend && npm run lint && npm run typecheck

test:
	cd server && go test -race ./...
	cd frontend && npm test

build:
	cd server && CGO_ENABLED=0 go build -trimpath ./cmd/intentkit
	cd frontend && npm run build
