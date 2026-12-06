.PHONY: dev sqlc templ css build-dashboard build-all test

GO ?= go
BINARY ?= bin/server

dev:
	$(GO) run ./cmd/server

sqlc:
	sqlc generate

templ:
	templ generate

css:
	npm --prefix web/storefront-css run build

build-dashboard:
	npm --prefix web/dashboard run build

build-all: sqlc templ css build-dashboard
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w" -o $(BINARY) ./cmd/server

test:
	$(GO) test -count=1 ./...
