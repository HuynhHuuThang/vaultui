PREFIX  ?= $(HOME)/.local
BIN     := vaultui
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

.PHONY: build install uninstall test vet clean

build:
	go build -ldflags "-s -w -X main.version=$(VERSION)" -o bin/$(BIN) .

install: build
	mkdir -p $(PREFIX)/bin
	install -m 0755 bin/$(BIN) $(PREFIX)/bin/$(BIN)
	@echo "installed $(PREFIX)/bin/$(BIN)"

uninstall:
	rm -f $(PREFIX)/bin/$(BIN)

test:
	go test ./...

vet:
	go vet ./...

clean:
	rm -rf bin
