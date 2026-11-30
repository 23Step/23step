VERSION ?= $(shell node -p "require('./desktop/package.json').version" 2>/dev/null || echo "0.2.0")
COMMIT  ?= $(shell git rev-parse --short=7 HEAD 2>/dev/null || echo "unknown")
BUILT_AT ?= $(shell date -u +"%Y-%m-%dT%H:%M:%SZ")
MOD := github.com/23Step/23step-client/cli

LDFLAGS := -s -w \
	-X $(MOD)/internal/selfupdate.Version=$(VERSION) \
	-X $(MOD)/internal/selfupdate.Commit=$(COMMIT) \
	-X $(MOD)/internal/selfupdate.BuiltAt=$(BUILT_AT)

.PHONY: build test test-desktop

build:
	cd cli && CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="$(LDFLAGS)" -o ../23step ./cmd/23step

test:
	cd cli && go test ./...

test-desktop:
	cd desktop && npm test
