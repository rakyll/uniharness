.PHONY: install test vet serve run

# Settings for `make serve`, e.g. `make serve ROOT=~/src FLAGS=-allow-bypass`.
ADDR  ?= 127.0.0.1:7777
ROOT  ?= $(CURDIR)
FLAGS ?=

install:
	go install ./cmd/openh

test:
	go test -race ./...

vet:
	gofmt -l . && go vet ./...

# Build and start the server; the web UI is at http://$(ADDR)/ui/.
serve:
	go run ./cmd/openh -addr $(ADDR) -root $(ROOT) $(FLAGS)

run: serve
