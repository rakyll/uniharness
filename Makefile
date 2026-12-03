.PHONY: install test vet run

install:
	go install ./cmd/openh

test:
	go test -race ./...

vet:
	gofmt -l . && go vet ./...

run: install
	openh
