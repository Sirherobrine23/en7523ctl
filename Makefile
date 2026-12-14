BINARY ?= en7523ctl
PREFIX ?= $(HOME)/.local

.PHONY: all build test vet install clean setcap format run _nodemodules

all: build

_nodemodules:
ifeq ("$(wildcard node_modules/)","")
	npm install
endif
	
build: _nodemodules
	go build -v -trimpath -o $(BINARY) ./cmd/en7523ctl

test: _nodemodules
	go test ./...

vet:
	go vet ./...

format: _nodemodules
	@gofmt -w -s -d $$(go list -f '{{.Dir}}' ./...)

run: format build
	./$(BINARY) --config ./config.json server

install: format build
	install -Dm0755 $(BINARY) $(DESTDIR)$(PREFIX)/bin/$(BINARY)

setcap:
	sudo setcap 'cap_net_bind_service,cap_net_raw=+ep' $(DESTDIR)$(PREFIX)/bin/$(BINARY)

clean:
	@rm -f $(BINARY)
	@rm -rf node_modules
