SHELL := /bin/sh

BINARY_UNIX := aicp
BINARY_WIN := aicp.exe
PKG_CMD := ./cmd/aicp
LDFLAGS := -s -w

.PHONY: fmt fmt-check vet test build build-windows check clean-bin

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

build:
	CGO_ENABLED=0 go build -ldflags="$(LDFLAGS)" -o $(BINARY_UNIX) $(PKG_CMD)

build-windows:
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -ldflags="$(LDFLAGS)" -o $(BINARY_WIN) $(PKG_CMD)

check: fmt-check vet test build build-windows

clean-bin:
	rm -f $(BINARY_UNIX) $(BINARY_WIN)
