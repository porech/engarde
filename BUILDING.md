# Building from source

## Prerequisites

- **Go** (the release workflow uses 1.25.3 for the full matrix, including Windows ARM32)
- **Node.js** (22.x recommended) and **npm** -- only needed for the web management frontend
- **Git** -- used to embed version information in the binaries
- **Make** -- for the automated build

## Choosing a build

From a clean checkout:

```sh
git clone --branch v2 https://github.com/porech/engarde.git
cd engarde
make integrated             # wg-engarde for this host, with the web manager
```

A platform target such as `make linux-amd64` builds all three executables for that platform. On native Windows, use the CI artifact or cross-compile from a Unix build host. Sign in to GitHub and select a successful [v2 build](https://github.com/porech/engarde/actions/workflows/build.yml?query=branch%3Av2) to download platform archives and SHA-256 checksums.

## Quick build (all platforms)

To build the frontend and the managed and relay binaries for the default matrix:

```sh
make
```

This produces binaries under `dist/{os}/{arch}/`:

```
dist/
  linux/      i386/ amd64/ arm/ arm64/
  windows/    i386/ amd64/ arm/ arm64/
  darwin/     amd64/ arm64/
```

You can also build a subset:

```sh
make linux          # all Linux architectures
make windows-arm64  # Windows ARM64 only
make client         # client for all platforms
make server-linux-amd64  # single target
```

Platform and single-binary targets prepare the frontend automatically, including with parallel Make. MIPS targets are available on request, for example `make linux-mipsle`. The development CI also packages these three Linux MIPS targets.

### Build without the web manager

A headless build needs Go and skips Node.js, npm and the generated frontend assets. It runs the relay with the same configuration. If `webManager.listenAddr` is set, the process logs a warning and leaves the HTTP listener disabled, including its management API.

```sh
make -j4 WEBMANAGER=0 linux-mipsle
# Or build directly for the current host
go build -tags headless ./cmd/engarde-client
go build -tags headless ./cmd/engarde-server
```

## Manual build

### 1. Build the frontend

Run `make frontend` to prepare the Angular assets for a direct Go build with the web manager. Make tracks the frontend sources and configuration and embeds the generated files from `internal/assets/browser/`.

### 2. Build the Go binaries

Each relay binary is built with `go build`, targeting `./cmd/engarde-client` or `./cmd/engarde-server`:

```sh
go build -ldflags "-s -w" -o engarde-client ./cmd/engarde-client
go build -ldflags "-s -w" -o engarde-server ./cmd/engarde-server
```

This builds for your current OS and architecture. The `-s -w` flags strip debug information to reduce binary size.

### Cross-compiling

Go supports cross-compilation natively via the `GOOS` and `GOARCH` environment variables. For example, to build the server for Linux ARM64:

```sh
GOOS=linux GOARCH=arm64 go build -ldflags "-s -w" -o engarde-server ./cmd/engarde-server
```

For Linux targets, you may want to disable CGO to produce fully static binaries:

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -ldflags "-s -w" -o engarde-server ./cmd/engarde-server
```

Common `GOOS`/`GOARCH` combinations:

| OS      | GOARCH  |
| ------- | ------- |
| linux   | 386, amd64, arm, arm64 |
| windows | 386, amd64, arm, arm64 |
| darwin  | amd64, arm64 |

See the full list with `go tool dist list`.

## Testing

Run `go test -race ./...` after building the frontend, or `go test -race -tags headless ./...` from a clean checkout. The [network resilience suite](tests/network/README.md) runs the client and server with kernel WireGuard over isolated Docker networks and can exercise path loss, NAT changes and session recovery.


The managed device has its own Go module. After `make frontend`, run
`(cd experiments/wg-bind && go test -race ./...)`. To test both modules
without frontend assets, use `go test -race -tags headless ./...` in each
module. The [managed profile workflow](.github/workflows/managed-profiles.yml)
also exercises Linux discovery and roaming, and native macOS and Windows
profile lifecycles.
