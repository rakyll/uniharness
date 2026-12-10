.PHONY: install proto test vet serve run docker-build docker

# Flags for `make serve` and `make docker`, e.g. `make serve FLAGS="-workdir ~/my-code -allow-bypass"`.
FLAGS ?=
IMAGE ?= uniharness
WORKDIR ?= $(CURDIR)
DOCKER_FLAGS ?=

install:
	go install ./cmd/uniharness

proto:
	protoc --go_out=. --go_opt=paths=source_relative --go-grpc_out=. --go-grpc_opt=paths=source_relative api/v1alpha1/agent_service.proto

test:
	go test -race ./...

vet:
	gofmt -l . && go vet ./...

# Build and start the server; the web UI is at http://127.0.0.1:7777/ui/ by default.
serve:
	go run ./cmd/uniharness $(FLAGS)

run: serve

docker-build:
	docker build -t $(IMAGE) .

# Build the Docker image and run it interactively on http://127.0.0.1:7777/ui/.
docker: docker-build
	docker run --rm -it \
		-p 127.0.0.1:7777:7777 \
		-v "$(WORKDIR):/workspace" \
		-e GEMINI_API_KEY \
		-e ANTHROPIC_API_KEY \
		-e OPENAI_API_KEY \
		$(DOCKER_FLAGS) \
		$(IMAGE) $(FLAGS)
