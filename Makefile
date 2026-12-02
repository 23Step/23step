VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
SELFUPDATE_PKG := github.com/23Step/23step/cli/pkg/selfupdate
LDFLAGS := -s -w -X $(SELFUPDATE_PKG).Version=$(VERSION) -X $(SELFUPDATE_PKG).Commit=$(COMMIT) -X $(SELFUPDATE_PKG).BuiltAt=$(DATE)

.PHONY: build dev sync-hooks test test-cli test-desktop test-hooks test-docs test-packaging

build:
	cd cli && CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="$(LDFLAGS)" -o ../23step ./cmd/23step

dev: build
	./23step serve --open

sync-hooks:
	PYTHONDONTWRITEBYTECODE=1 python3 -B scripts/sync-hooks.py

test: test-cli test-desktop test-hooks test-docs test-packaging

test-cli:
	cd cli && go test ./...

test-desktop:
	cd desktop && node --test test/security.test.js test/updater.test.js test/preferences.test.js

test-hooks:
	PYTHONDONTWRITEBYTECODE=1 python3 -B scripts/sync-hooks.py --check
	PYTHONDONTWRITEBYTECODE=1 python3 -B -m unittest discover -s tests/hooks -p "test_*.py" -v
	cd integrations/grokbot && PYTHONDONTWRITEBYTECODE=1 python3 -B -m unittest test_turn.py -v
	PYTHONDONTWRITEBYTECODE=1 python3 -B -c "import pathlib; [compile(p.read_text(encoding='utf-8'), str(p), 'exec') for p in sorted(list(pathlib.Path('.agents/hooks').rglob('*.py')) + list(pathlib.Path('.cursor/hooks').rglob('*.py')))]"

test-docs:
	node --test docs/site.test.mjs

test-packaging:
	PYTHONDONTWRITEBYTECODE=1 python3 -B -m unittest packaging/test_packaging.py -v
	bash -n packaging/build-linux-packages.sh packaging/build-linux-repos.sh
