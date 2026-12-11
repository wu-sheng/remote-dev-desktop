GO     ?= $(shell command -v go 2>/dev/null || echo /usr/local/go/bin/go)
GOFMT  ?= $(shell $(GO) env GOROOT)/bin/gofmt
BIN    := bin/desktop-server
PREFIX ?= $(HOME)/.local
UNIT   := $(HOME)/.config/systemd/user/desktop-server.service

.PHONY: all build test lint install install-web clean

all: lint test build

build:
	$(GO) build -trimpath -o $(BIN) ./cmd/desktop-server

test:
	$(GO) test -race -count=1 ./...

lint:
	$(GO) vet ./...
	@out="$$($(GOFMT) -l .)"; if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

# Install the platform server as a systemd user service and (re)start it.
install: build
	install -D -m 755 $(BIN) $(PREFIX)/bin/desktop-server
	install -D -m 644 deploy/desktop-server.service $(UNIT)
	systemctl --user daemon-reload
	systemctl --user enable desktop-server.service
	systemctl --user restart desktop-server.service

# Install the login page that HAProxy serves, then reload it (needs sudo). The desktop page
# is embedded in desktop-server, so `make install` ships it.
install-web:
	sudo install -o root -g root -m 644 web/login.html /etc/haproxy/aoe/
	sudo haproxy -c -q -f /etc/haproxy/haproxy.cfg
	sudo systemctl reload haproxy

clean:
	rm -f $(BIN) haproxy/build/haproxy.cfg.candidate haproxy/build/haproxy.cfg.test
