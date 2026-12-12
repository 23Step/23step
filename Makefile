VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
SELFUPDATE_PKG := github.com/23Step/23step/cli/pkg/selfupdate
LDFLAGS := -s -w -X $(SELFUPDATE_PKG).Version=$(VERSION) -X $(SELFUPDATE_PKG).Commit=$(COMMIT) -X $(SELFUPDATE_PKG).BuiltAt=$(DATE)
ifdef STEP23_LICENSE_PUBKEY
EE_LDFLAGS := $(LDFLAGS) -X github.com/23Step/23step/server/ee/licensing.DefaultPublicKey=$(STEP23_LICENSE_PUBKEY)
else
EE_LDFLAGS := $(LDFLAGS)
endif

.PHONY: build build-server build-server-ee dev sync-hooks sync-security check-ee-boundary \
	test test-cli test-desktop test-hooks test-docs test-packaging test-server test-server-ee \
	docker-build docker-build-ee

build:
	cd cli && CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="$(LDFLAGS)" -o ../23step ./cmd/23step

build-server:
	cd server && CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="$(LDFLAGS)" -o ../23step-api ./cmd/api
	cd server && CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="$(LDFLAGS)" -o ../23step-migrate ./cmd/migrate

build-server-ee:
	cd server && CGO_ENABLED=0 go build -tags ee -trimpath -buildvcs=false -ldflags="$(EE_LDFLAGS)" -o ../23step-api ./cmd/api
	cd server && CGO_ENABLED=0 go build -tags ee -trimpath -buildvcs=false -ldflags="$(EE_LDFLAGS)" -o ../23step-migrate ./cmd/migrate
	cd server && CGO_ENABLED=0 go build -tags ee -trimpath -buildvcs=false -ldflags="-s -w" -o ../23step-e2e-provision ./cmd/e2e-provision

dev: build
	./23step serve --open

sync-hooks:
	PYTHONDONTWRITEBYTECODE=1 python3 -B scripts/sync-hooks.py

sync-security:
	PYTHONDONTWRITEBYTECODE=1 python3 -B scripts/sync-security.py

check-ee-boundary:
	bash scripts/check-ee-boundary.sh

test: check-ee-boundary test-cli test-desktop test-hooks test-docs test-packaging

test-cli:
	PYTHONDONTWRITEBYTECODE=1 python3 -B scripts/sync-security.py --check
	cd cli && go test ./...

test-server:
	cd server && TEST_DB=sqlite go test ./internal/lastlook/... ./internal/prpreview/...
	cd server && TEST_DB=sqlite go test -run 'TestSQLiteSelfHostAuthAndRelay' ./internal/tenant/...
	cd server && TEST_DB=sqlite go test -run 'TestSelfHost' ./internal/api/...
	cd server && TEST_DB=sqlite go test -tags ee -run 'TestBadgeRelay|TestEnterpriseLicenseGatingRuntime' ./internal/api/...

test-server-ee:
	cd server && go test -tags ee ./ee/licensing/...
	cd server && go test -tags ee ./...

test-desktop:
	cd desktop && node --test test/security.test.js test/updater.test.js test/preferences.test.js test/login-item.test.js test/watchtower.test.js test/user-questions.test.js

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

docker-build:
	docker build --target oss -t 23step:local .

docker-build-ee:
	docker build --target ee -t 23step-ee:local .
