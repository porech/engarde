module github.com/porech/engarde/v2/experiments/wg-bind

go 1.23.1

require (
	github.com/porech/engarde/v2 v2.0.0
	golang.zx2c4.com/wireguard v0.0.0-20250521234502-f333402bd9cb
)

require (
	golang.org/x/text v0.24.0
	gopkg.in/yaml.v2 v2.4.0
)

require (
	golang.org/x/crypto v0.37.0
	golang.org/x/net v0.39.0
	golang.org/x/sys v0.32.0
	golang.zx2c4.com/wintun v0.0.0-20230126152724-0fa3db229ce2 // indirect
	golang.zx2c4.com/wireguard/windows v0.5.3
)

replace github.com/porech/engarde/v2 => ../..
