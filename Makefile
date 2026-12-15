BUF ?= buf
GOBIN ?= $(shell go env GOPATH)/bin
BUILD_DIR ?= $(shell mktemp -d)

.PHONY: all
all: generate lint test

# tools installs the CLIs that are not go tool directives in go.mod. The protoc
# plugins are `go tool` entries and need no installation.
.PHONY: tools
tools:
	go install github.com/bufbuild/buf/cmd/buf@v1.72.0

.PHONY: generate
generate:
	$(BUF) lint
	$(BUF) generate --exclude-path proto/ladulas/sync
	$(BUF) generate --template buf.gen.sync.yaml --path proto/ladulas/sync
	go mod tidy

.PHONY: lint
lint:
	golangci-lint run

.PHONY: test
test:
	go test ./...

# viewer has nothing to compile: the bundle in viewer/assets — the phones' diff
# pane — is plain HTML, CSS and ES modules with no dependencies and no build
# step, embedded as written. The target runs the checks that keep it that way —
# no remote resources, no markup assignment, no inline code, every import
# resolving, and no file beyond the diff pane's own.
.PHONY: viewer
viewer:
	go test ./viewer/

# docs checks that the four documents still reach each other: every relative
# link resolves, and every #anchor is a heading that exists. A renamed heading
# is the failure this catches, because nothing else would — the page still
# renders, and the reader who followed the link lands at the top of a long
# document and gives up.
.PHONY: docs
docs:
	go test ./docs/

# GUI_TAGS selects the desktop build. `gui` is the Fyne application (decision
# BB), which needs cgo and the GL, X11 and Wayland headers — on Arch mesa,
# libx11, libxcursor, libxrandr, libxinerama, libxi, libxxf86vm, wayland and
# libxkbcommon; on Debian and Ubuntu gcc, pkg-config, libgl1-mesa-dev,
# xorg-dev, libwayland-dev and libxkbcommon-dev. There is no second toolkit to
# choose between any more; the variable stays so a build can add a tag of its
# own.
GUI_TAGS ?= gui

# build compiles everything to a scratch directory; no binaries in the tree.
.PHONY: build
build:
	go build -o $(BUILD_DIR)/ ./cmd/...
	@echo "built into $(BUILD_DIR)"

# gui builds the desktop application with the tray and the approval windows.
.PHONY: gui
gui:
	go build -tags $(GUI_TAGS) -o $(BUILD_DIR)/ ./cmd/ladulas
	@echo "built into $(BUILD_DIR)"

# install puts the three commands on the PATH, `ladulas` with the desktop
# application in it.
#
# The daemon and the signer go first, and that order is the point: they have no
# GUI in them and need no cgo, so a machine missing the GL headers fails on the
# last line with `ladulasd` and `ladulas-sign` already installed, rather than on
# the first with nothing installed at all — which is what `install` did while
# `ladulas` came first and a missing webkit failed in pkg-config.
.PHONY: install
install:
	go install ./cmd/ladulasd
	go install ./cmd/ladulas-sign
	go install -tags $(GUI_TAGS) ./cmd/ladulas

# install-headless installs the same three commands with no desktop application
# in any of them, for a box that has no display, or no GL headers and no wish
# to install them.
#
# `install` on such a box now gets as far as `ladulasd` and `ladulas-sign` and
# then fails on `ladulas`, which leaves the machine with no `ladulas` on the
# PATH at all; this is the answer when it should not build a window. The
# `ladulas` it installs still runs every other verb; only `ladulas gui`
# refuses.
#
# `ladulas-relay` is not here, the same as in `install` — it is a separate
# service that runs on one host, not part of a workstation install.
.PHONY: install-headless
install-headless:
	go install ./cmd/ladulas ./cmd/ladulasd ./cmd/ladulas-sign
	@echo "installed ladulas, ladulasd and ladulas-sign into $(GOBIN) without the desktop application"

# install-aliases links ttrun and docat to the installed ladulas, which runs
# as either tool when called by that name (decision BD). It is a target of its
# own rather than part of install because it replaces whatever ttrun and docat
# are in $(GOBIN): on a machine still running docat's own daemon, that is the
# binary its unit starts, and the switch is the fleet migration's to make.
.PHONY: install-aliases
install-aliases:
	@test -x $(GOBIN)/ladulas || { echo "$(GOBIN)/ladulas does not exist — run make install first."; exit 1; }
	ln -sf ladulas $(GOBIN)/ttrun
	ln -sf ladulas $(GOBIN)/docat

# install-dropin points an already-installed ladulas.service at the binary this
# tree just built, by overriding ExecStart in a systemd drop-in.
#
# It is for the case where the unit in force is a *package's* — the Arch
# packages install /usr/lib/systemd/user/ladulas.service with
# ExecStart=/usr/bin/ladulasd — because then `make install` and a restart are
# not a deployment: the restart brings the packaged binary back up and the
# freshly installed one in $(GOBIN) is never looked at. That sequence was run
# as if it were a deployment for some time before anybody checked, which is why
# this is a target and not a paragraph in a document.
#
# Nothing here is needed when the unit came from contrib/ladulas.service, which
# already names %h/go/bin/ladulasd. Writing the drop-in anyway is harmless.
#
# The empty ExecStart= is required: it clears the unit's own value, and without
# it systemd rejects the second one, because ExecStart may only be given once
# for a Type=simple service.
SYSTEMD_USER ?= $(HOME)/.config/systemd/user
DROPIN = $(SYSTEMD_USER)/ladulas.service.d/dev-binary.conf

.PHONY: install-dropin
install-dropin:
	@test -x $(GOBIN)/ladulasd || { \
		echo "$(GOBIN)/ladulasd does not exist — run make install-headless (or make install) first."; \
		echo "Writing the drop-in anyway would leave a unit that fails to start."; \
		exit 1; \
	}
	@mkdir -p $(dir $(DROPIN))
	@{ \
		echo '# Written by `make install-dropin`; edits are lost on the next run.'; \
		echo '# Points the unit at the development build instead of whatever'; \
		echo '# ExecStart the installed unit names. `make uninstall-dropin`'; \
		echo '# removes it and hands the service back to that binary.'; \
		echo '[Service]'; \
		echo 'ExecStart='; \
		echo 'ExecStart=$(GOBIN)/ladulasd run'; \
	} > $(DROPIN)
	systemctl --user daemon-reload
	@echo "ladulas.service now runs $(GOBIN)/ladulasd; restart it to pick that up"

.PHONY: uninstall-dropin
uninstall-dropin:
	rm -f $(DROPIN)
	@rmdir $(dir $(DROPIN)) 2>/dev/null || true
	systemctl --user daemon-reload
	@echo "ladulas.service runs its unit's own ExecStart again; restart it to pick that up"

# install-launchd is the macOS way to run the daemon: it writes the launchd
# agent in contrib/ to ~/Library/LaunchAgents, pointing at the ladulasd in
# $(GOBIN), and (re)loads it. Run it after make install-headless. Like a
# restart on Linux it seals the store; `ladulas unlock` opens it.
LAUNCHD_LABEL ?= nu.wetterberg.ladulas
LAUNCHD_PLIST ?= $(HOME)/Library/LaunchAgents/$(LAUNCHD_LABEL).plist

.PHONY: install-launchd
install-launchd:
	@test -x $(GOBIN)/ladulasd || { echo "$(GOBIN)/ladulasd does not exist — run make install-headless first."; exit 1; }
	@mkdir -p $(dir $(LAUNCHD_PLIST)) $(HOME)/Library/Logs/ladulas
	sed -e 's|@GOBIN@|$(GOBIN)|g' -e 's|@HOME@|$(HOME)|g' contrib/$(LAUNCHD_LABEL).plist > $(LAUNCHD_PLIST)
	-launchctl bootout gui/$$(id -u)/$(LAUNCHD_LABEL) 2>/dev/null
	@# bootout returns before the job is gone, and bootstrapping over it
	@# fails with "Input/output error".
	@for i in 1 2 3 4 5 6 7 8 9 10; do \
		launchctl print gui/$$(id -u)/$(LAUNCHD_LABEL) >/dev/null 2>&1 || break; \
		sleep 0.5; \
	done
	launchctl bootstrap gui/$$(id -u) $(LAUNCHD_PLIST)
	@echo "ladulasd is running under launchd; unlock it with: ladulas unlock"

.PHONY: uninstall-launchd
uninstall-launchd:
	-launchctl bootout gui/$$(id -u)/$(LAUNCHD_LABEL)
	rm -f $(LAUNCHD_PLIST)

# ICON_MASTER is the app icon every size in the tree is derived from — the
# theme sizes below, the packages', the windows'. It is itself composed by
# `make icons` from the drawings in internal/branding/source/, which are the
# only pictures made by hand.
ICON_MASTER ?= internal/branding/icon-1024.png
ICON_SOURCE = internal/branding/source

# icons composes the master from the sheaf and its background, in a rounded
# square with transparent corners, and regenerates what internal/branding
# embeds: the master's 128-pixel downscale for the windows, and the tray glyph
# trimmed, squared and scaled, as drawn for a light bar and inverted for a dark
# one. Run it after changing anything in source/; internal/branding's test fails
# until you do, which is how a copy is allowed to exist at all.
.PHONY: icons
icons:
	magick -size 1024x1024 xc:none -fill white \
		-draw "roundrectangle 32,32 991,991 216,216" \
		\( $(ICON_SOURCE)/background.png -resize '1024x1024!' \) \
		+swap -compose CopyOpacity -composite \
		\( $(ICON_SOURCE)/sheaf.png -trim +repage -resize x680 \) \
		-gravity center -geometry +0+6 -compose Over -composite \
		-strip $(ICON_MASTER)
	magick $(ICON_MASTER) -resize 128x128 -strip internal/branding/icon-128.png
	magick $(ICON_SOURCE)/tray.png -trim +repage -background none -gravity center \
		-extent '%[fx:max(w,h)*1.08]x%[fx:max(w,h)*1.08]' -resize 128x128 \
		-strip internal/branding/tray-light-128.png
	magick internal/branding/tray-light-128.png -channel RGB -negate +channel \
		-strip internal/branding/tray-dark-128.png
	go test ./internal/branding/

# install-desktop puts the menu entry and the icon theme sizes in the user's own
# directories, for a machine running `make install` rather than a package. It
# needs no root, and it does not touch the login session — that is
# install-autostart below, deliberately separate.
#
# The entry is installed under the application's ID, nu.wetterberg.ladulas,
# because that is what a Wayland compositor matches a window's app_id against
# to find its icon and its name (decision BB). The windows carry their own icon
# (branding.AppIcon), so the theme sizes are for the menu and the launcher.
# Exec is rewritten to the installed binary, since contrib/$(DESKTOP_ENTRY)
# names /usr/bin for the packages.
XDG_DATA ?= $(HOME)/.local/share
AUTOSTART ?= $(HOME)/.config/autostart
ICON_SIZES = 16 22 24 32 48 64 128 256 512
DESKTOP_ENTRY = nu.wetterberg.ladulas.desktop

.PHONY: install-desktop
install-desktop:
	@for size in $(ICON_SIZES); do \
		mkdir -p $(XDG_DATA)/icons/hicolor/$${size}x$${size}/apps; \
		magick $(ICON_MASTER) -resize $${size}x$${size} -strip \
			$(XDG_DATA)/icons/hicolor/$${size}x$${size}/apps/ladulas.png; \
	done
	mkdir -p $(XDG_DATA)/applications
	sed 's|^Exec=.*|Exec=$(GOBIN)/ladulas gui|' contrib/$(DESKTOP_ENTRY) \
		> $(XDG_DATA)/applications/$(DESKTOP_ENTRY)
	@# The entry's name before the Fyne shell; a second entry would be a
	@# second menu item.
	rm -f $(XDG_DATA)/applications/ladulas.desktop
	-gtk-update-icon-cache -q -t -f $(XDG_DATA)/icons/hicolor 2>/dev/null || true
	-update-desktop-database -q $(XDG_DATA)/applications 2>/dev/null || true
	@echo "installed the menu entry and the icon"

# install-autostart starts the desktop application at login, which is what the
# packages do by putting the same entry in /etc/xdg/autostart. It is its own
# target because starting something at somebody's login is a decision and not a
# build step, and `make uninstall-autostart` takes it back out.
.PHONY: install-autostart
install-autostart: install-desktop
	mkdir -p $(AUTOSTART)
	cp $(XDG_DATA)/applications/$(DESKTOP_ENTRY) $(AUTOSTART)/$(DESKTOP_ENTRY)
	rm -f $(AUTOSTART)/ladulas.desktop
	@echo "the desktop application will start at login"

.PHONY: uninstall-autostart
uninstall-autostart:
	rm -f $(AUTOSTART)/$(DESKTOP_ENTRY) $(AUTOSTART)/ladulas.desktop
	@echo "the desktop application will not start at login"

# install-env points the session's SSH_AUTH_SOCK at this agent, so that ssh,
# ssh-add and git find it without a line in anybody's shell rc.
#
# It is not part of `install`, for the reason install-autostart is not: taking
# over SSH_AUTH_SOCK for a whole login session is a decision about the machine
# and not a build step, and a tool whose entire claim is that nothing happens
# without being approved should not quietly redirect the SSH agent of every
# program the user runs. `ladulas doctor` is how somebody finds out they want
# it — it says the variable is unset, and names this target.
#
# It takes effect at the next login. `systemctl --user import-environment` will
# not do it: the user manager reads environment.d at its own startup, and
# nothing re-reads it for a session already running.
ENVIRONMENT_D ?= $(HOME)/.config/environment.d

.PHONY: install-env
install-env:
	mkdir -p $(ENVIRONMENT_D)
	cp contrib/50-ladulas-agent.conf $(ENVIRONMENT_D)/50-ladulas-agent.conf
	@echo "SSH_AUTH_SOCK will point at the Ladulås agent from the next login"

.PHONY: uninstall-env
uninstall-env:
	rm -f $(ENVIRONMENT_D)/50-ladulas-agent.conf
	@echo "removed; SSH_AUTH_SOCK is whatever it was before from the next login"

# There is no phone target here: nothing in this repository compiles against
# gomobile, so nothing here notices when a change to pkg/ stops being bindable
# (§21). gomobile takes strings, signed integers, booleans, []byte, errors and
# types declared in the bound package, and an exported signature widened past
# that list builds fine here and then fails where it is bound.
