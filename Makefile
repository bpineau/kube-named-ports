.PHONY: all build install fmt lint test envtest clean

all: build

build:
	CGO_ENABLED=0 go build -trimpath .

install:
	CGO_ENABLED=0 go install -trimpath .

fmt:
	go fmt ./...

lint:
	golangci-lint run ./...

test:
	go test -race -timeout 3m -cover ./...

envtest:
	@assets="$$(go run sigs.k8s.io/controller-runtime/tools/setup-envtest@v0.25.3 use -p path '1.37.x')" && \
	KUBEBUILDER_ASSETS="$$assets" go test -race -timeout 2m -run '^TestManagerWatchesServices$$' ./cmd

clean:
	go clean
	rm -rf dist/
