.PHONY: install test vet serve run

# Flags for `make serve`, e.g. `make serve FLAGS="-root ~/src -allow-bypass"`.
FLAGS ?=

install:
	go install ./cmd/openh

test:
	go test -race ./...

vet:
	gofmt -l . && go vet ./...

# Build and start the server; the web UI is at http://127.0.0.1:7777/ui/ by default.
serve:
	go run ./cmd/openh $(FLAGS)

run: serve
