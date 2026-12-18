.PHONY: run test lint build docker

run:
	go run ./cmd/server

test:
	go test -race -count=1 ./...

lint:
	@test -z "$$(gofmt -l .)" || (echo "run gofmt:" && gofmt -l . && exit 1)
	go vet ./...

build:
	CGO_ENABLED=0 go build -trimpath -o bin/server ./cmd/server

docker:
	docker build -t go-payments-service .
