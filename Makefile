SHELL := /bin/sh

BINARY_UNIX := aicp
BINARY_WIN := aicp.exe
PKG_CMD := ./cmd/aicp
LDFLAGS := -s -w

.PHONY: fmt fmt-check vet test test-race bench build build-windows build-windows-upx check clean-bin

fmt:
	gofmt -w .

fmt-check:
	@unformatted=$$(gofmt -l .); \
	if [ -n "$$unformatted" ]; then \
		echo "Unformatted Go files:"; \
		echo "$$unformatted"; \
		exit 1; \
	fi

vet:
	go vet ./...

test:
	go test -v ./...

test-race:
	go test -race -count=1 ./...

bench:
	go test -run=^$$ -bench=. -benchmem ./internal/...

build:
	CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o $(BINARY_UNIX) $(PKG_CMD)

build-windows:
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o $(BINARY_WIN) $(PKG_CMD)

build-windows-upx: build-windows
	@if command -v upx >/dev/null 2>&1; then \
		upx --best --lzma $(BINARY_WIN); \
	else \
		echo "Notice: upx not found in PATH; keeping standard stripped $(BINARY_WIN)"; \
	fi

check: fmt-check vet test build build-windows

clean-bin:
	rm -f $(BINARY_UNIX) $(BINARY_WIN)
