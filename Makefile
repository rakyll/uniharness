.PHONY: build test vet run

build:
	go build -o bin/openh ./cmd/openh

test:
	go test -race ./...

vet:
	gofmt -l . && go vet ./...

run: build
	./bin/openh
