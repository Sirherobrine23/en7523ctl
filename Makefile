BINARY ?= en7523ctl
PREFIX ?= $(HOME)/.local

.PHONY: all build test vet install clean setcap

all: build

build:
	go build -v -trimpath -o $(BINARY) ./cmd/en7523ctl

test:
	go test ./...

vet:
	go vet ./...

install: clean build
	install -Dm0755 $(BINARY) $(DESTDIR)$(PREFIX)/bin/$(BINARY)

setcap:
	sudo setcap 'cap_net_bind_service=+ep' $(DESTDIR)$(PREFIX)/bin/$(BINARY)

clean:
	rm -f $(BINARY)
