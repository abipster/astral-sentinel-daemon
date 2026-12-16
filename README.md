# Astral Sentinel daemon

Astral Sentinel is a Linux daemon that watches the 12V-2x6 (12VHPWR) power
connector on the ASUS ROG Astral RTX 5090, pin by pin.

> Status: early development. The commands build but do nothing useful yet.

## Layout

| Path                     | What it holds                     |
| ------------------------ | --------------------------------- |
| `cmd/astral-sentineld`   | The daemon                        |
| `cmd/astral-sentinelctl` | The command-line client           |

More folders arrive with the code that needs them.

## Build

You need Go (the version in `go.mod`), gcc (the NVML bindings use cgo), make
and [golangci-lint](https://golangci-lint.run/) v2.

```sh
make build   # build bin/astral-sentineld and bin/astral-sentinelctl
make test    # run the unit tests
make lint    # run golangci-lint
make         # list every target
```
