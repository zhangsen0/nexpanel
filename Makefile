SHELL := /bin/sh
GO ?= go
VERSION ?= 0.1.0

.PHONY: build test vet race stdlib cross self-test release clean

build:
	CGO_ENABLED=0 $(GO) build -o bin/paneld ./cmd/paneld
	CGO_ENABLED=0 $(GO) build -o bin/nexpanel ./cmd/nexpanel

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

race:
	$(GO) test -race ./...

stdlib:
	CGO_ENABLED=0 ./scripts/check-stdlib-only.sh

cross:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -o /dev/null ./cmd/paneld
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build -o /dev/null ./cmd/paneld
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 $(GO) build -o /dev/null ./cmd/paneld

self-test: build
	./bin/paneld --self-test

release:
	VERSION=$(VERSION) ./scripts/package-release.sh

clean:
	rm -rf bin dist
