PREFIX ?= $(HOME)/.local
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

build:
	go build -ldflags "-s -w -X main.version=$(VERSION)" -o bin/updatr .

install: build
	install -d $(PREFIX)/bin
	install -m 0755 bin/updatr $(PREFIX)/bin/updatr

clean:
	rm -rf bin

.PHONY: build install clean
