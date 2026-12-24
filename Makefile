GO     ?= $(shell command -v go 2>/dev/null || echo /usr/local/go/bin/go)
GOFMT  ?= $(shell $(GO) env GOROOT)/bin/gofmt
BIN    := bin/desktop-server
DEMOBIN := bin/demo-gateway
FILEBIN := bin/file-gateway
PREFIX ?= $(HOME)/.local
UNIT   := $(HOME)/.config/systemd/user/desktop-server.service
DEMOUNIT := $(HOME)/.config/systemd/user/demo-gateway.service
FILEUNIT := $(HOME)/.config/systemd/user/file-gateway.service
# The file gateway's transfers: its only storage directory.
TRANSFERS := $(HOME)/.local/share/remote-dev-desktop/transfers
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

.PHONY: all build build-demo-gateway build-file-gateway test lint install install-demo-gateway install-file-gateway install-web install-test-slice check-owner clean \
	plan-resources install-resources check-resources remove-resources \
	plan-docker-resources install-docker-resources check-docker-resources remove-docker-resources

all: lint test build

build:
	$(RUN) $(GO) build -trimpath -o $(BIN) ./cmd/desktop-server

# The demo gateway (cmd/demo-gateway) is a separate service, not part of the default build, so
# a checkout without it still builds, lints and tests. install-demo-gateway builds it on demand.
build-demo-gateway:
	$(RUN) $(GO) build -trimpath -o $(DEMOBIN) ./cmd/demo-gateway

# The file gateway (cmd/file-gateway) is a separate service too, built and installed on demand.
build-file-gateway:
	$(RUN) $(GO) build -trimpath -o $(FILEBIN) ./cmd/file-gateway

test:
	$(RUN) $(GO) test -race -count=1 ./...
	$(RUN) python3 -m unittest discover -s scripts -p 'test_*.py'

lint:
	$(RUN) $(GO) vet ./...
	@out="$$($(RUN) $(GOFMT) -l .)" || exit 1; if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

# Install the platform server as a systemd user service that starts at boot, and (re)start it.
# It touches only desktop-server, never the demo gateway, so a desktop deploy leaves running
# demos alone. Boot start needs lingering: loginctl enable-linger $(USER).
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

# Install the demo gateway as its own enabled user service on 127.0.0.1:8091, and (re)start it.
# Separate from `make install` on purpose: deploying the desktop never restarts the gateway, and
# a host that does not run demos never installs it. Needs cmd/demo-gateway and the unit in deploy/.
install-demo-gateway: build-demo-gateway
	install -D -m 755 $(DEMOBIN) $(PREFIX)/bin/demo-gateway
	mkdir -p $(dir $(DEMOUNIT))
	sed -e 's|%h/.local/bin/demo-gateway|$(PREFIX)/bin/demo-gateway|' deploy/demo-gateway.service > $(DEMOUNIT)
	chmod 644 $(DEMOUNIT)
	@loginctl show-user "$$(id -un)" -p Linger 2>/dev/null | grep -q yes || \
		echo "note: lingering is off, so the service starts at login, not at boot: loginctl enable-linger $$(id -un)"
	systemctl --user daemon-reload
	systemctl --user enable demo-gateway.service
	systemctl --user restart demo-gateway.service

# Install the file gateway as its own enabled user service on its private socket
# ($XDG_RUNTIME_DIR/remote-dev-desktop/files.sock), and (re)start it. Separate from `make install`:
# deploying the desktop never restarts it, and a restart cuts off transfers in progress, never
# the transfers kept in $(TRANSFERS). Touches neither HAProxy nor the demo gateway.
install-file-gateway: build-file-gateway
	install -D -m 755 $(FILEBIN) $(PREFIX)/bin/file-gateway
	mkdir -p -m 700 $(TRANSFERS)
	mkdir -p $(dir $(FILEUNIT))
	sed -e 's|%h/.local/bin/file-gateway|$(PREFIX)/bin/file-gateway|' deploy/file-gateway.service > $(FILEUNIT)
	chmod 644 $(FILEUNIT)
	@loginctl show-user "$$(id -un)" -p Linger 2>/dev/null | grep -q yes || \
		echo "note: lingering is off, so the service starts at login, not at boot: loginctl enable-linger $$(id -un)"
	systemctl --user daemon-reload
	systemctl --user enable file-gateway.service
	systemctl --user restart file-gateway.service

# Install the login page that HAProxy serves, titled for OWNER, then reload HAProxy (needs
# sudo). The desktop page is embedded in desktop-server, so `make install` ships it.
install-web: check-owner build
	mkdir -p $(dir $(LOGIN))
	$(BIN) --owner "$$OWNER" --print-login-page > $(LOGIN)
	sudo install -o root -g root -m 644 $(LOGIN) /etc/haproxy/aoe/login.html
	sudo haproxy -c -q -f /etc/haproxy/haproxy.cfg
	sudo systemctl reload haproxy

# Install the slice that bounds this repository's tests and checks on this host (12 GiB for
# all of them, 2 GiB each: scripts/bounded), then run one command in it. Restarts nothing.
install-test-slice:
	install -D -m 644 deploy/rddtests.slice $(SLICE)
	systemctl --user daemon-reload
	$(RUN) cat /proc/self/cgroup

# Opt-in resource protection for the 32-CPU workstation VM (docs/resource-protection.md).
# Run as the workstation user. The scripts call sudo -n themselves and restart nothing.
# `make install` never runs these.
plan-resources install-resources check-resources remove-resources:
	python3 scripts/desktop-resources $(@:-resources=)

# Docker's default cgroup-parent (rddwork.slice), separate from the targets above.
plan-docker-resources install-docker-resources check-docker-resources remove-docker-resources:
	python3 scripts/docker-resources.py $(@:-docker-resources=)

# OWNER goes into the systemd unit inside double quotes: keep out what systemd or sed reads.
check-owner:
	@case "$$OWNER" in *[\"\\%\$$\|\&]*) echo 'OWNER may not contain " \ % $$ | or &' >&2; exit 1;; esac

clean:
	rm -f $(BIN) $(DEMOBIN) $(FILEBIN) bin/ai-memory $(LOGIN) haproxy/build/haproxy.cfg.candidate haproxy/build/haproxy.cfg.test

# Isolated, optional engineering memory service. Install as the workstation user.
MEMORY_REPO ?= $(shell gh api user --jq .login)/remotedev.ws-ai-memory
.PHONY: build-ai-memory install-ai-memory check-ai-memory
build-ai-memory:
	$(RUN) $(GO) build -trimpath -o bin/ai-memory ./cmd/ai-memory

install-ai-memory: build-ai-memory
	scripts/install-ai-memory "$(MEMORY_REPO)"
	$(RUN) python3 scripts/register-ai-memory.py

check-ai-memory:
	$(RUN) python3 scripts/register-ai-memory.py --check

# For code-only updates on an installed host. Keep the database and the
# desktop services online, and preserve the systemd-owned listening socket.
.PHONY: upgrade-ai-memory-service
upgrade-ai-memory-service: build-ai-memory
	systemctl is-active --quiet ai-memory.socket
	sudo -n install -d -m2750 -o ai-memory -g "$$(id -gn)" /var/cache/ai-memory-schedules
	sudo -n install -m644 deploy/ai-memory/ai-memory.service /etc/systemd/system/
	sudo -n systemctl daemon-reload
	sudo -n install -m755 bin/ai-memory /opt/ai-memory/ai-memory.new
	sudo -n mv /opt/ai-memory/ai-memory.new /opt/ai-memory/ai-memory
	sudo -n systemctl restart ai-memory.service
	$(RUN) python3 scripts/register-ai-memory.py

# Optional signed-in reviews on HAProxy hosts. Use after the base memory installation.
.PHONY: install-memory-review
install-memory-review: build-ai-memory
	test -d /var/lib/haproxy
	sudo -n install -m644 deploy/ai-memory/ai-memory-review.socket /etc/systemd/system/
	sudo -n install -Dm644 deploy/ai-memory/review.conf /etc/systemd/system/ai-memory.service.d/review.conf
	sudo -n install -m755 bin/ai-memory /opt/ai-memory/ai-memory.new
	sudo -n mv /opt/ai-memory/ai-memory.new /opt/ai-memory/ai-memory
	sudo -n systemctl daemon-reload
	sudo -n systemctl restart ai-memory.service
