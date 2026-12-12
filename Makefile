GO     ?= $(shell command -v go 2>/dev/null || echo /usr/local/go/bin/go)
GOFMT  ?= $(shell $(GO) env GOROOT)/bin/gofmt
BIN    := bin/desktop-server
PREFIX ?= $(HOME)/.local
UNIT   := $(HOME)/.config/systemd/user/desktop-server.service
SLICE  := $(HOME)/.config/systemd/user/rddtests.slice
# Go commands run through scripts/bounded: memory-bounded on a host with the test slice or
# desktop-server's unit installed, plain elsewhere (CI).
RUN    := scripts/bounded
LOGIN  := build/login.html

# Whose desktop it is: the pages are titled "<OWNER>'s Remote Development Desktop" (plain
# "Remote Development Desktop" when empty). Set it once in local.mk (OWNER = Sheng) or per
# run (make install install-web OWNER=Sheng). It may not contain " \ % $ | or &.
-include local.mk
OWNER  ?=
export OWNER

.PHONY: all build test lint install install-web install-test-slice check-owner clean

all: lint test build

build:
	$(RUN) $(GO) build -trimpath -o $(BIN) ./cmd/desktop-server

test:
	$(RUN) $(GO) test -race -count=1 ./...

lint:
	$(RUN) $(GO) vet ./...
	@out="$$($(RUN) $(GOFMT) -l .)" || exit 1; if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

# Install the platform server as a systemd user service that starts at boot, and
# (re)start it. Boot start needs lingering: loginctl enable-linger $(USER).
install: check-owner build
	install -D -m 755 $(BIN) $(PREFIX)/bin/desktop-server
	mkdir -p $(dir $(UNIT))
	sed -e 's|%h/.local/bin/desktop-server|$(PREFIX)/bin/desktop-server|' \
	    -e "/^ExecStart=/s|\$$|$${OWNER:+ --owner \"$$OWNER\"}|" deploy/desktop-server.service > $(UNIT)
	chmod 644 $(UNIT)
	@loginctl show-user "$$(id -un)" -p Linger 2>/dev/null | grep -q yes || \
		echo "note: lingering is off, so the service starts at login, not at boot: loginctl enable-linger $$(id -un)"
	systemctl --user daemon-reload
	systemctl --user enable desktop-server.service
	systemctl --user restart desktop-server.service

# Install the login page that HAProxy serves, titled for OWNER, then reload HAProxy (needs
# sudo). The desktop page is embedded in desktop-server, so `make install` ships it.
install-web: check-owner build
	mkdir -p $(dir $(LOGIN))
	$(BIN) --owner "$$OWNER" --print-login-page > $(LOGIN)
	sudo install -o root -g root -m 644 $(LOGIN) /etc/haproxy/aoe/login.html
	sudo haproxy -c -q -f /etc/haproxy/haproxy.cfg
	sudo systemctl reload haproxy

# Install the slice that bounds this repository's tests and checks on this host (6 GiB for
# all of them, 2 GiB each: scripts/bounded), then run one command in it. Restarts nothing.
install-test-slice:
	install -D -m 644 deploy/rddtests.slice $(SLICE)
	systemctl --user daemon-reload
	$(RUN) cat /proc/self/cgroup

# OWNER goes into the systemd unit inside double quotes: keep out what systemd or sed reads.
check-owner:
	@case "$$OWNER" in *[\"\\%\$$\|\&]*) echo 'OWNER may not contain " \ % $$ | or &' >&2; exit 1;; esac

clean:
	rm -f $(BIN) $(LOGIN) haproxy/build/haproxy.cfg.candidate haproxy/build/haproxy.cfg.test
