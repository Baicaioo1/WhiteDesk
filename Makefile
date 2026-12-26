VERSION ?= $(shell sed -n 's/.*AppVersion = "\([^"]*\)".*/\1/p' internal/config/version.go | head -n 1)
MAC_ENV := MACOSX_DEPLOYMENT_TARGET=12.3

.PHONY: dev test test-race vet vet-win check build-mac build-win release-mac

dev:
	sh ./build.sh --native-dev

test:
	$(MAC_ENV) go test -count=1 ./...

test-race:
	$(MAC_ENV) go test -race -count=1 ./...

vet:
	$(MAC_ENV) go vet ./...

vet-win:
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet ./...

check: test-race vet vet-win
	python3 scripts/sync_readme.py --check

build-mac:
	VERSION=$(VERSION) sh ./build.sh --mac-only

build-win:
	VERSION=$(VERSION) sh ./build.sh --win-only

release-mac:
	bash scripts/upload_macos_release.sh v$(VERSION)
