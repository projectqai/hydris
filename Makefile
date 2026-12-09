.PHONY: licenses all build clean frontend aio android desktop docker_bins desktop-dev all pre-release release install-tools docker desktop_windows setup deeptest blackbox test-media cli_headless proto proto_go proto_ts proto_python

VERSION := $(shell git describe --always --dirty --tags)
LDFLAGS  = -X 'github.com/projectqai/hydris/pkg/version.Version=$(VERSION)'

# Build variant knobs. TAGS selects Go build tags; VARIANT is a filename infix
# so variant artifacts don't collide with the stock ones. Both empty by default.
TAGS    ?=
VARIANT ?=
# Expands to "-ext" for VARIANT=ext, empty otherwise (the "-" is added here so
# callers pass a bare name, e.g. VARIANT=ext).
variant_infix = $(if $(VARIANT),-$(VARIANT))

# The Linux binaries load what the node has at runtime (hardware video
# encoders and decoders, OpenH264, libvpx, libjpeg-turbo): built without
# cgo, but linked dynamically, so they run with or without those
# libraries. The CLI names glibc's loader and runs on any glibc
# distribution; the Docker binaries name musl's (Alpine). The headless
# ARMv5 build loads none of them and stays static, so it runs anywhere:
# gaal has no loader on 32-bit ARM, and builtin/all leaves moxgo out.
LINUX_TAGS = $(TAGS)

export PATH := $(shell go env GOPATH)/bin:$(PATH)

default: all

setup:
	go tool lefthook install
	bun i

install-tools:
	go install google.golang.org/protobuf/cmd/protoc-gen-go@latest
	go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@latest
	go install connectrpc.com/connect/cmd/protoc-gen-connect-go@latest
	go install github.com/pseudomuto/protoc-gen-doc/cmd/protoc-gen-doc@latest
	go install github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@latest
	go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.14.0
	go install golang.org/x/vuln/cmd/govulncheck@latest
	go install github.com/google/go-licenses/v2@latest

# Regenerate the vendored proto bindings from proto/*.proto. The proto sources
# now live in-tree under proto/ (Go bindings wired via the go.mod replace, TS
# bindings consumed by view/ as the @projectqai/proto workspace package).
proto: proto_go proto_ts proto_python

proto_go:
	$(MAKE) -C proto/go generate

proto_ts:
	$(MAKE) -C proto/ts generate

proto_python:
	$(MAKE) -C proto/python generate

frontend:
	bun i
	$(MAKE) proto_ts
	bun run build:web

all:
	make frontend
	make cli
	make cli_headless
	make desktop
	make android
	make docker

cli: cli_linux cli_windows cli_mac

cli_linux:
	CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -tags "$(LINUX_TAGS)" -ldflags="$(LDFLAGS)" -o bin/hydris-cli$(variant_infix)-linux-amd64-$(VERSION) .
	tar -cJf bin/hydris-cli$(variant_infix)-linux-amd64-$(VERSION).tar.xz -C bin hydris-cli$(variant_infix)-linux-amd64-$(VERSION)
	rm bin/hydris-cli$(variant_infix)-linux-amd64-$(VERSION)
	CGO_ENABLED=0 GOOS=linux   GOARCH=arm64 go build -tags "$(LINUX_TAGS)" -ldflags="$(LDFLAGS)" -o bin/hydris-cli$(variant_infix)-linux-arm64-$(VERSION) .
	tar -cJf bin/hydris-cli$(variant_infix)-linux-arm64-$(VERSION).tar.xz -C bin hydris-cli$(variant_infix)-linux-arm64-$(VERSION)
	rm bin/hydris-cli$(variant_infix)-linux-arm64-$(VERSION)

# Linux binaries for the Docker image (Alpine): the CLI's, but with musl's
# loader as their interpreter. In dist/docker, as the Dockerfile names
# them, apart from bin/, whose hydris-* files are release downloads.
docker_bins:
	mkdir -p dist/docker
	CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build $(if $(TAGS),-tags "$(TAGS)") -ldflags="$(LDFLAGS) -I /lib/ld-musl-x86_64.so.1" -o dist/docker/hydris-amd64 .
	CGO_ENABLED=0 GOOS=linux   GOARCH=arm64 go build $(if $(TAGS),-tags "$(TAGS)") -ldflags="$(LDFLAGS) -I /lib/ld-musl-aarch64.so.1" -o dist/docker/hydris-arm64 .

# Headless build without embedded frontend
cli_headless:
	CGO_ENABLED=0 GOOS=linux   GOARCH=arm GOARM=5 go build -tags "noui $(TAGS)" -ldflags="$(LDFLAGS) -s -w" -o bin/hydris-cli$(variant_infix)-linux-armv5-$(VERSION) .
	tar -cJf bin/hydris-cli$(variant_infix)-linux-armv5-$(VERSION).tar.xz -C bin hydris-cli$(variant_infix)-linux-armv5-$(VERSION)
	rm bin/hydris-cli$(variant_infix)-linux-armv5-$(VERSION)

cli_windows:
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build $(if $(TAGS),-tags "$(TAGS)") -ldflags="$(LDFLAGS)" -o bin/hydris-cli$(variant_infix)-windows-amd64-$(VERSION).exe .
	cd bin && zip hydris-cli$(variant_infix)-windows-amd64-$(VERSION).zip hydris-cli$(variant_infix)-windows-amd64-$(VERSION).exe && rm hydris-cli$(variant_infix)-windows-amd64-$(VERSION).exe

cli_mac:
	CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build $(if $(TAGS),-tags "$(TAGS)") -ldflags="$(LDFLAGS)" -o bin/hydris-cli$(variant_infix)-macos-arm64-$(VERSION) .
	tar -cJf bin/hydris-cli$(variant_infix)-macos-arm64-$(VERSION).tar.xz -C bin hydris-cli$(variant_infix)-macos-arm64-$(VERSION)
	rm bin/hydris-cli$(variant_infix)-macos-arm64-$(VERSION)

desktop: desktop_windows desktop_mac

desktop_native:
	cd desktop && go build -ldflags="$(LDFLAGS)" -o ../bin/hydris-desktop-$$(go env GOOS)-$$(go env GOARCH)-$(VERSION) .

# Compile the native macOS HAL dylib (run once on a Mac).
# Provides BLE (CoreBluetooth), serial (IOKit/POSIX) and joystick (GameController) access.
hal_dylib:
	clang -dynamiclib -framework Foundation -framework IOKit -framework CoreBluetooth -framework GameController \
		-arch arm64 -O2 -fobjc-arc -mmacosx-version-min=12.0 \
		hal/macos/hal_serial.m hal/macos/hal_ble.m hal/macos/hal_joystick.m \
		-o hal/macos/libhydris_hal.dylib

# Compile the native macOS WKWebView helper (run once on a Mac).
# Produces a universal binary (arm64 + x86_64).
desktop_shim:
	clang -framework Cocoa -framework WebKit -arch arm64 -arch x86_64 \
		-O2 -mmacosx-version-min=11.3 \
		-o desktop/shim/hydris-webview-webkit desktop/shim/main.m

# Compile the CEF-based macOS webview (run once on a Mac).
# Requires: cmake, clang++. Downloads CEF automatically.
desktop_shim_chrome:
	cd desktop/shim && ./fetch_cef.sh
	cd desktop/shim && $(MAKE) all

# ONNX Runtime for embedded moxgo, bundled into the macOS, Windows and
# Android builds. moxgo's runtime rules say what each platform ships
# (ONNX Runtime; on Android also Qualcomm's QNN plugin, while Snapdragon
# phones download Qualcomm's QNN runtime itself on first use); `moxgo
# runtime bundle` of the moxgo version hydris builds with fetches it from
# upstream and checks it against the hashes moxgo pins.
MOXGO_VERSION := $(shell go list -m -f '{{.Version}}' github.com/aep/moxgo)
MOXGO_RUNTIME = build/moxgo-runtime/$(MOXGO_VERSION)
moxgo_bundle = rm -rf $(1) && go run github.com/aep/moxgo@$(MOXGO_VERSION) runtime bundle --runtime-flat $(2) -o $(1)

$(MOXGO_RUNTIME)/macos-arm64/.bundled:
	$(call moxgo_bundle,$(@D),--fact os=darwin --fact arch=arm64)
	touch $@

$(MOXGO_RUNTIME)/windows-amd64/.bundled:
	$(call moxgo_bundle,$(@D),--fact os=windows --fact arch=amd64)
	touch $@

# In Android's jniLibs layout, <dir>/arm64-v8a/lib*.so, which must hold
# libraries only: the marker goes beside it.
$(MOXGO_RUNTIME)/android/.bundled:
	$(call moxgo_bundle,$(@D)/arm64-v8a,--fact os=android --fact arch=arm64)
	touch $@

# macOS WKWebView build — lightweight, uses system WebKit.
desktop_mac: $(MOXGO_RUNTIME)/macos-arm64/.bundled
	@test -f desktop/shim/hydris-webview-webkit || (echo "run 'make desktop_shim' on a Mac first" && false)
	cd desktop && CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build $(if $(TAGS),-tags "$(TAGS)") -ldflags="$(LDFLAGS)" -o ../bin/hydris-desktop$(variant_infix)-macos-arm64-$(VERSION) .
	$(call make_app_bundle_base,bin/hydris-desktop$(variant_infix)-macos-arm64-$(VERSION),bin/Hydris.app)
	cp desktop/shim/hydris-webview-webkit bin/Hydris.app/Contents/MacOS/hydris-webview
	@test -f hal/macos/libhydris_hal.dylib && cp hal/macos/libhydris_hal.dylib bin/Hydris.app/Contents/MacOS/libhydris_hal.dylib || echo "warning: HAL dylib not built, run 'make hal_dylib' on a Mac"
	$(call codesign_app,bin/Hydris.app)
	cd bin && rm -f hydris-desktop$(variant_infix)-macos-arm64-$(VERSION).zip && zip -r hydris-desktop$(variant_infix)-macos-arm64-$(VERSION).zip Hydris.app
	rm -rf bin/Hydris.app bin/hydris-desktop$(variant_infix)-macos-arm64-$(VERSION)

# macOS CEF/Chromium build — full Chromium browser engine.
desktop_mac_chrome: $(MOXGO_RUNTIME)/macos-arm64/.bundled
	@test -f desktop/shim/hydris-webview || (echo "run 'make desktop_shim_chrome' on a Mac first" && false)
	@test -f desktop/shim/hydris-webview-helper || (echo "run 'make desktop_shim_chrome' on a Mac first" && false)
	cd desktop/shim && ./fetch_cef.sh arm64
	cd desktop && CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -ldflags="$(LDFLAGS)" -o ../bin/hydris-desktop-macos-chrome-arm64-$(VERSION) .
	$(call make_app_bundle_base,bin/hydris-desktop-macos-chrome-arm64-$(VERSION),bin/Hydris-Chrome.app)
	cp desktop/shim/hydris-webview bin/Hydris-Chrome.app/Contents/MacOS/hydris-webview
	cp -R desktop/shim/cef/Release/Chromium\ Embedded\ Framework.framework bin/Hydris-Chrome.app/Contents/Frameworks/
	mkdir -p "bin/Hydris-Chrome.app/Contents/Frameworks/hydris-webview Helper.app/Contents/MacOS"
	cp desktop/shim/hydris-webview-helper \
		"bin/Hydris-Chrome.app/Contents/Frameworks/hydris-webview Helper.app/Contents/MacOS/hydris-webview Helper"
	cp desktop/shim/HelperInfo.plist "bin/Hydris-Chrome.app/Contents/Frameworks/hydris-webview Helper.app/Contents/Info.plist"
	$(call codesign_app,bin/Hydris-Chrome.app)
	cd bin && rm -f hydris-desktop-macos-chrome-arm64-$(VERSION).zip && zip -r hydris-desktop-macos-chrome-arm64-$(VERSION).zip Hydris-Chrome.app
	rm -rf bin/Hydris-Chrome.app bin/hydris-desktop-macos-chrome-arm64-$(VERSION)

# Shared app bundle base — Go binary, icon, Info.plist. No webview shim.
define make_app_bundle_base
	rm -rf $(2)
	mkdir -p $(2)/Contents/MacOS $(2)/Contents/Resources $(2)/Contents/Frameworks
	cp $(1) $(2)/Contents/MacOS/hydris
	cp $(MOXGO_RUNTIME)/macos-arm64/* $(2)/Contents/Frameworks/
	cp assets/icons/hydris.icns $(2)/Contents/Resources/hydris.icns
	sed 's/VERSION/$(VERSION)/g' desktop/Info.plist > $(2)/Contents/Info.plist
endef

define codesign_app
	@if which codesign >/dev/null 2>&1; then \
		codesign --force --deep --sign - $(1); \
	elif which rcodesign >/dev/null 2>&1; then \
		rcodesign sign $(1); \
	else \
		echo "warning: no codesign or rcodesign found, skipping signing"; \
	fi
endef

desktop_windows: $(MOXGO_RUNTIME)/windows-amd64/.bundled
	x86_64-w64-mingw32-windres desktop/hydris.rc -O coff -o desktop/hydris_windows.syso
	cd desktop && CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build $(if $(TAGS),-tags "$(TAGS)") -ldflags="$(LDFLAGS) -H windowsgui" -o ../bin/hydris-desktop$(variant_infix)-windows-amd64-$(VERSION).exe .
	cd bin && zip hydris-desktop$(variant_infix)-windows-amd64-$(VERSION).zip hydris-desktop$(variant_infix)-windows-amd64-$(VERSION).exe && rm hydris-desktop$(variant_infix)-windows-amd64-$(VERSION).exe
	zip -j bin/hydris-desktop$(variant_infix)-windows-amd64-$(VERSION).zip $(MOXGO_RUNTIME)/windows-amd64/*.dll

android: android_aar
	cp android/aar/build/outputs/aar/aar-release.aar view/packages/hydris-engine/android/libs/hydris.aar
	cd view/packages/hydris-engine/android/libs && unzip -o hydris.aar classes.jar 'jni/*' -d . && unzip -o hydris.aar libs/classes.jar -d . && mv libs/classes.jar go-classes.jar && rmdir libs 2>/dev/null || true
	cp hal/android/build/intermediates/compile_library_classes_jar/release/bundleLibCompileToJarRelease/classes.jar view/packages/hydris-engine/android/libs/hal-classes.jar
	bun i
	# native libraries are extracted on install, so moxgo finds the bundled
	# runtime as files in the app's native library directory; compressing
	# them into the APK needs more Gradle heap than expo's 2 GB
	env 'ORG_GRADLE_PROJECT_expo.useLegacyPackaging=true' GRADLE_OPTS='-Dorg.gradle.jvmargs=-Xmx6g -XX:MaxMetaspaceSize=512m' bun run build:android
	mkdir -p bin
	cp view/apps/foss/android/app/build/outputs/apk/release/app-release.apk bin/hydris-android$(variant_infix)-arm64-$(VERSION).apk
	@echo adb install -r bin/hydris-android$(variant_infix)-arm64-$(VERSION).apk

android_go:
	cd android && go mod tidy && go install golang.org/x/mobile/cmd/gomobile && gomobile init && gomobile bind -target=android/arm64 -androidapi 24 $(if $(TAGS),-tags "$(TAGS)") -ldflags "-checklinkname=0 $(LDFLAGS)" -o hydris-go.aar

android_aar: android_go $(MOXGO_RUNTIME)/android/.bundled
	cp android/hydris-go.aar android/aar/libs/hydris-go.aar
	cd android && ./gradlew :aar:assembleRelease -PonnxruntimeJni=$(abspath $(MOXGO_RUNTIME)/android)

android_test: android_aar
	cd android && ./gradlew :testapp:assembleDebug
	adb install -r android/testapp/build/outputs/apk/debug/testapp-debug.apk

DOCKER_IMAGE ?= ghcr.io/projectqai/hydris

MUSL_ARCH = $(if $(filter arm64,$(shell go env GOARCH)),aarch64,x86_64)

docker:
	CGO_ENABLED=0 GOOS=linux go build -ldflags="$(LDFLAGS) -I /lib/ld-musl-$(MUSL_ARCH).so.1" -o bin/hydris-$$(go env GOARCH) .
	docker build -t $(DOCKER_IMAGE):$(VERSION) .
	rm -f bin/hydris-$$(go env GOARCH)

pre-release: vet
	@[ -z "$$(git status --porcelain)" ]                                || (echo "FAIL: working tree is dirty" && false)
	@echo "$(VERSION)" | grep -qv dirty                                 || (echo "FAIL: version is dirty" && false)
	@echo "$(VERSION)" | grep -qE '^v[0-9]+\.[0-9]+\.[0-9]+'           || (echo "FAIL: tag doesn't look like vX.Y.Z" && false)

release: pre-release
	sed 's|ORIGIN_URL|file://$(CURDIR)|' scripts/copy.bara.sky > /tmp/copy.bara.sky
	copybara migrate /tmp/copy.bara.sky default --force --init-history --git-destination-non-fast-forward
	git fetch github
	git -c user.name="Project Q" -c user.email="opensource@project-q.ai" tag -f $(VERSION) github/main
	git push -f github $(VERSION)



deeptest:
	mkdir -p view/apps/foss/build
	touch view/apps/foss/build/.gitkeep
	go run ./cmd/deeptest

# The media tests with an H264 decoder required: those that decode fail
# instead of skipping without one (the platform's own, or libopenh264).
test-media:
	mkdir -p view/apps/foss/build
	touch view/apps/foss/build/.gitkeep
	HYDRIS_REQUIRE_DECODER=1 go test -race ./hal/... ./pkg/media/... ./pkg/mediaserver/... ./builtin/webcam/...

# Black-box security/behaviour tests: drive a real node over the wire (bun + connect-es).
# Standalone (not part of `make deeptest`); run explicitly or in CI.
# Prebuild the binary so a cold-cache go build doesn't overrun bun's hook timeout.
blackbox:
	@command -v bun >/dev/null || { echo "FAIL: bun not found (needed for test/blackbox)"; exit 1; }
	go build
	cd test/blackbox && bun install --frozen-lockfile && HYDRIS_BIN=$(CURDIR)/hydris bun test


clean:
	rm -rf bin/
	rm -rf view/dist

# Only allow non-copyleft licenses: fail on forbidden (AGPL, SSPL), restricted
# (GPL, LGPL), reciprocal (MPL, EPL, CDDL) and unclassifiable licenses.
# Each module is scanned for every OS it ships on, since deps differ per GOOS.
# Ignored:
#  - our own modules: hydris has no root LICENSE, proto/go's license sits one
#    level up in proto/LICENSE.txt
#  - goja/ftoa: its Lucent license is a permissive notice license the
#    classifier doesn't recognise
#  - mattn/go-localereader (windows only, via bubbletea): MIT per its README
#    but ships no LICENSE file
LICENSE_DISALLOWED ?= forbidden,restricted,reciprocal,unknown
LICENSE_IGNORE = github.com/projectqai github.com/dop251/goja/ftoa github.com/mattn/go-localereader
LICENSE_SCANS  = .:linux .:darwin .:windows desktop:linux desktop:darwin desktop:windows android:android
licenses:
	@set -e; for scan in $(LICENSE_SCANS); do \
		dir=$${scan%%:*}; goos=$${scan##*:}; \
		echo "go-licenses: $$dir (GOOS=$$goos)"; \
		(cd $$dir && GOOS=$$goos go-licenses check ./... --disallowed_types=$(LICENSE_DISALLOWED) $(foreach m,$(LICENSE_IGNORE),--ignore $(m))); \
	done

lint: vet

vet:
	mkdir -p view/apps/foss/build
	touch view/apps/foss/build/.gitkeep
	go fmt ./...
	go vet ./...
	go test  ./...
	go test -race ./...
	golangci-lint run ./...
	govulncheck ./...
	$(MAKE) licenses
	cd desktop && go mod tidy && [ -z "$$(git diff --name-only go.mod go.sum)" ] || (echo "FAIL: desktop/go.mod or desktop/go.sum is out of date; run 'cd desktop && go mod tidy'" && false)
	cd android && go mod tidy && [ -z "$$(git diff --name-only go.mod go.sum)" ] || (echo "FAIL: android/go.mod or android/go.sum is out of date; run 'cd android && go mod tidy'" && false)
