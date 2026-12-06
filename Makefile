# MIPS builds are available as individual targets outside the release matrix.
linux_platforms := linux-i386 linux-amd64 linux-arm linux-arm64 linux-mips linux-mipsle linux-mips64
windows_platforms := windows-i386 windows-amd64 windows-arm windows-arm64
darwin_platforms := darwin-amd64 darwin-arm64
platforms := $(linux_platforms) $(windows_platforms) $(darwin_platforms)
client_targets := $(addprefix client-,$(platforms))
server_targets := $(addprefix server-,$(platforms))

all: client server integrated-release

WEBMANAGER ?= 1
export WEBMANAGER
ifeq ($(WEBMANAGER),1)
frontend_dep := frontend
else ifneq ($(WEBMANAGER),0)
$(error WEBMANAGER must be 0 or 1)
endif

.DELETE_ON_ERROR:
.PHONY: all frontend $(platforms) $(client_targets) $(server_targets)
frontend: internal/assets/browser/index.html

internal/assets/browser/index.html: $(shell find webmanager/src) webmanager/angular.json webmanager/package.json webmanager/package-lock.json webmanager/tsconfig.json webmanager/.browserslistrc
	cd webmanager && npm ci && npm run build-prod
	rm -rf internal/assets/browser
	cp -R webmanager/dist/webmanager/browser internal/assets/
	touch $@

$(platforms): %: client-% server-%
$(client_targets) $(server_targets): $(frontend_dep)
	GOOS=$(os) GOARCH=$(arch) ./build-scripts/build.sh $(role)

# Binary target names are role-os-arch. Go calls the i386 architecture 386.
role = $(word 1,$(subst -, ,$@))
os = $(word 2,$(subst -, ,$@))
arch = $(patsubst i386,386,$(word 3,$(subst -, ,$@)))
$(addprefix client-,$(linux_platforms)) $(addprefix server-,$(linux_platforms)): export CGO_ENABLED := 0

linux: linux-i386 linux-amd64 linux-arm linux-arm64
windows: windows-i386 windows-amd64 windows-arm windows-arm64
darwin: darwin-amd64 darwin-arm64

# Type-specific builds
client-i386: client-linux-i386 client-windows-i386
client-amd64: client-linux-amd64 client-windows-amd64 client-darwin-amd64
client-arm: client-linux-arm client-windows-arm
client-arm64: client-linux-arm64 client-windows-arm64 client-darwin-arm64
server-i386: server-linux-i386 server-windows-i386
server-amd64: server-linux-amd64 server-windows-amd64 server-darwin-amd64
server-arm: server-linux-arm server-windows-arm
server-arm64: server-linux-arm64 server-windows-arm64 server-darwin-arm64
client: client-i386 client-amd64 client-arm client-arm64
server: server-i386 server-amd64 server-arm server-arm64

# Integrated WireGuard device. Keep the two relay executables independently usable.
integrated_targets := $(addprefix integrated-,$(platforms))
.PHONY: integrated integrated-release $(integrated_targets)
integrated: integrated-$(shell go env GOOS)-$(patsubst 386,i386,$(shell go env GOARCH))
integrated-release: $(filter-out integrated-linux-mips%,$(integrated_targets))
$(platforms): %: integrated-%
$(integrated_targets): $(frontend_dep)
	cd experiments/wg-bind && GOOS=$(os) GOARCH=$(arch) CGO_ENABLED=0 go build $(if $(filter 0,$(WEBMANAGER)),-tags=headless) -trimpath -ldflags="-s -w" -o ../../dist/$(os)/$(word 3,$(subst -, ,$@))/wg-engarde$(if $(filter windows,$(os)),.exe) ./cmd/wg-engarde
