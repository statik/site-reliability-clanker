.PHONY: build web demo test lint lint-core lint-go destroy clean-data bundle release dmg \
	runner-image macos-test release-check release-images publish

build:
	go build -o bin/clanker ./cmd/clanker

web:
	cd web && pnpm install --frozen-lockfile && pnpm build

# One command from clone to the running demo. Open http://127.0.0.1:7070 when it listens.
demo: build web
	./bin/clanker up

# The files that a released binary carries, so that it needs no checkout. Only committed
# files go in, and the built dashboard.
bundle: web
	git archive --format=tar HEAD platform runbooks apps/paperboat packs > internal/bundle/bundle.tar
	tar -rf internal/bundle/bundle.tar web/dist
	gzip -9 -f internal/bundle/bundle.tar

VERSION ?= $(shell git describe --tags --always --dirty)
GO_RELEASE_BUILD = CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)"

# The registry of the images of the releases.
RELEASE_REGISTRY := ghcr.io/statik/site-reliability-clanker

# The checks before a release: VERSION is the tag of a release on HEAD, and the checkout has
# no change that is not committed.
release-check:
	@echo "$(VERSION)" | grep -Eqx 'v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?' || \
		{ echo "VERSION=$(VERSION) is not the tag of a release such as v0.5.0" >&2; exit 1; }
	@git tag --points-at HEAD | grep -qx "$(VERSION)" || \
		{ echo "HEAD does not have the tag $(VERSION)" >&2; exit 1; }
	@test -z "$$(git status --porcelain)" || \
		{ echo "the checkout has changes that are not committed" >&2; exit 1; }

# The runner image (linux/arm64 and linux/amd64) and the application images (linux/arm64) of
# a release, built with the local Docker buildx and pushed to RELEASE_REGISTRY: run
# `docker login ghcr.io` first.
# dist/images.json gets the digest of each image as the registry reports it.
release-images: release-check bundle
	scripts/release/push-images.sh $(RELEASE_REGISTRY) $(VERSION) dist/images.json

# RELEASE_IMAGES is the file of `make release-images`. With it, each binary except
# dist/clanker-linux-arm64 carries the manifest of the release (internal/release): the
# runner and application images by digest, the SHA-256 of dist/clanker-linux-arm64, which
# is the binary of the core and is built first, without a manifest, and the disk images of
# the core. scripts/release/coreimage builds those disk images with ops and the Nanos kernel
# of the release (release.Nanos): dist/clanker-core-arm64.img.gz for AWS and
# dist/clanker-core-gcp-arm64.tar.gz for Google Cloud from that binary, and
# dist/clanker-core-gcp-amd64.tar.gz for Google Cloud from an x86-64 binary of the core,
# also without a manifest, in build/core-image. The installer on Google Cloud uses the
# x86-64 image: Nanos has no network on Arm instances there (nanovms/nanos#2209).
# dist/release.json is the manifest with the SHA-256 of every binary. Without RELEASE_IMAGES
# no binary carries a manifest, nothing reads a registry, ops is not needed, and the
# installer on AWS builds the images from a checkout.
RELEASE_IMAGES ?=
OPS ?= $(shell command -v ops || echo $(HOME)/.ops/bin/ops)
CORE_IMAGE_WORK := build/core-image
CORE_IMAGE_TOOL = go run ./scripts/release/coreimage -ops "$(OPS)" -work $(CORE_IMAGE_WORK)
# The x86-64 binary of the core for the image on Google Cloud. It is not a release asset.
CORE_AMD64 := $(CORE_IMAGE_WORK)/clanker-linux-amd64-core
MANIFEST_TOOL = go run ./scripts/release/manifest -images $(RELEASE_IMAGES) \
	-core-image $(CORE_IMAGE_WORK)/aws.json -core-image-gcp $(CORE_IMAGE_WORK)/gcp.json \
	-core-image-gcp-amd64 $(CORE_IMAGE_WORK)/gcp-amd64.json \
	-version $(VERSION) -commit "$$(git rev-parse HEAD)"

# Self-contained binaries for each platform, with checksums, in dist/.
release: $(if $(RELEASE_IMAGES),release-check) bundle
	mkdir -p dist
	GOOS=linux GOARCH=arm64 $(GO_RELEASE_BUILD) -tags bundle -o dist/clanker-linux-arm64 ./cmd/clanker
	tags=bundle; \
	if [ -n "$(RELEASE_IMAGES)" ]; then \
		$(CORE_IMAGE_TOOL) -cloud aws -binary dist/clanker-linux-arm64 \
			-out dist/clanker-core-arm64.img.gz -info $(CORE_IMAGE_WORK)/aws.json || exit 1; \
		$(CORE_IMAGE_TOOL) -cloud gcp -binary dist/clanker-linux-arm64 \
			-out dist/clanker-core-gcp-arm64.tar.gz -info $(CORE_IMAGE_WORK)/gcp.json || exit 1; \
		GOOS=linux GOARCH=amd64 $(GO_RELEASE_BUILD) -tags bundle -o $(CORE_AMD64) \
			./cmd/clanker || exit 1; \
		$(CORE_IMAGE_TOOL) -cloud gcp -arch amd64 -binary $(CORE_AMD64) \
			-out dist/clanker-core-gcp-amd64.tar.gz \
			-info $(CORE_IMAGE_WORK)/gcp-amd64.json || exit 1; \
		$(MANIFEST_TOOL) -out internal/release/release.json dist/clanker-linux-arm64 || exit 1; \
		tags=bundle,release; \
	fi; \
	for platform in darwin-arm64 darwin-amd64 linux-amd64; do \
		GOOS=$${platform%-*} GOARCH=$${platform#*-} $(GO_RELEASE_BUILD) -tags $$tags \
			-o dist/clanker-$$platform ./cmd/clanker || exit 1; \
	done
	if [ -n "$(RELEASE_IMAGES)" ]; then \
		$(MANIFEST_TOOL) -out dist/release.json dist/clanker-darwin-arm64 \
			dist/clanker-darwin-amd64 dist/clanker-linux-arm64 dist/clanker-linux-amd64; \
	fi
	cd dist && shasum -a 256 clanker-* > checksums.txt

# The macOS app in a disk image, dist/SRC.dmg. docs/MACOS-RELEASE.md has the settings
# for a signed and notarized image. Without them the image is for a local test only.
dmg: release
	scripts/macos/package.sh $(VERSION)
	cd dist && shasum -a 256 clanker-* SRC.dmg > checksums.txt

# The unit tests of the macOS app, with the Sparkle of scripts/macos/sparkle-tools.sh. They
# need Xcode, which has the test frameworks.
macos-test:
	scripts/macos/sparkle-tools.sh
	DEVELOPER_DIR="$${DEVELOPER_DIR:-/Applications/Xcode.app/Contents/Developer}" \
		swift test --package-path macos

# Uploads the release that `make dmg VERSION=<tag> RELEASE_IMAGES=dist/images.json` built
# to GitHub, with the appcast of the app (scripts/macos/appcast.sh).
publish: release-check
	scripts/release/publish.sh $(VERSION)

RUNNER_IMAGE ?= clanker-runner:$(VERSION)

# The image of the runner, loaded into the local Docker for one platform: linux/arm64 for a
# Fargate task, linux/amd64 for a Cloud Run job. A release builds both (push-images.sh). The
# binary in it has the flags of a release, from the same commit as the core.
RUNNER_PLATFORM ?= linux/arm64

runner-image: bundle
	docker buildx build --platform $(RUNNER_PLATFORM) --build-arg VERSION=$(VERSION) \
		--file build/runner/Dockerfile --tag $(RUNNER_IMAGE) --load .

test:
	go test ./...
	cd apps/paperboat && go test ./...
	opa test runbooks/policy

# The core of the control plane must run as a unikernel, which cannot start a program.
CORE_PACKAGES := agent api applayer audit awsdenial awsrunner awstarget chatops detect dispatch \
	drift forge gcemetadata gcprunner gcpsecrets gcptarget jobspec layerpreview monitor notify \
	observation ollama orchestrator otlp ownsettings pack packinputs permtable planfacts policy \
	price release runbook scrub signin store tcprelay

lint-core:
	scripts/lint-core.sh $(CORE_PACKAGES)

# The packs in apps/ and packs/, and the runbook, host and hook scripts of the packs in
# packs/.
PACK_DIRS := $(wildcard apps/*/ packs/*/)
PACK_SCRIPTS := $(wildcard packs/*/runbooks/*.sh packs/*/host/*.sh packs/*/extras/scripts/*.sh)

# The size limits in .golangci.yml, for the lines that the branch changes since it left main.
lint-go:
	golangci-lint run --new-from-merge-base=origin/main ./...
	cd apps/paperboat && golangci-lint run --new-from-merge-base=origin/main ./...

lint: lint-core lint-go
	test -z "$$(gofmt -l cmd internal scripts apps/paperboat)"
	for dir in $(PACK_DIRS); do go run ./cmd/clanker pack validate $$dir || exit 1; done
	go vet ./...
	cd apps/paperboat && go vet ./...
	tofu fmt -check -recursive platform internal/setup/stack
	opa check runbooks/policy
	shellcheck apps/paperboat/runbooks/*.sh apps/paperboat/build.sh ops/run-local.sh scripts/*.sh \
		scripts/verify/*.sh scripts/macos/*.sh scripts/release/*.sh build/runner/*.sh \
		internal/setup/stack/*/*.sh \
		platform/modules/*/*/*.sh $(PACK_SCRIPTS)
	shfmt -i 2 -d apps/paperboat/runbooks apps/paperboat/build.sh ops/run-local.sh scripts \
		build/runner internal/setup/stack platform/modules $(PACK_SCRIPTS)

destroy: build
	./bin/clanker destroy --env local

# Removes the control-plane database, repositories and logs. Destroy the environment first.
clean-data:
	for name in $$(docker ps -a --filter label=clanker.data=$(abspath .clanker) --format '{{.Names}}'); do \
		docker rm -f $$name && docker volume rm $$name; \
	done
	trash .clanker
