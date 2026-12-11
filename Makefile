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

# Install the platform server as a systemd user service that starts at boot, and
# (re)start it. Boot start needs lingering: loginctl enable-linger $(USER).
install: build
	install -D -m 755 $(BIN) $(PREFIX)/bin/desktop-server
	mkdir -p $(dir $(UNIT))
	sed 's|%h/.local/bin/desktop-server|$(PREFIX)/bin/desktop-server|' deploy/desktop-server.service > $(UNIT)
	chmod 644 $(UNIT)
	@loginctl show-user "$$(id -un)" -p Linger 2>/dev/null | grep -q yes || \
		echo "note: lingering is off, so the service starts at login, not at boot: loginctl enable-linger $$(id -un)"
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
