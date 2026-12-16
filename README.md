# Astral Sentinel daemon

Astral Sentinel is a Linux daemon that watches the 12V-2x6 (12VHPWR) power
connector on the ASUS ROG Astral RTX 5090, pin by pin.

> Status: early development. The commands build but do nothing useful yet.

## Layout

| Path                     | What it holds                     |
| ------------------------ | --------------------------------- |
| `cmd/astral-sentineld`   | The daemon                        |
| `cmd/astral-sentinelctl` | The command-line client           |
| `internal/core/config`   | Config format, loader, validation |
| `examples`               | Example configs                   |

More folders arrive with the code that needs them.

## Build

You need Go (the version in `go.mod`), gcc (the NVML bindings use cgo), make
and [golangci-lint](https://golangci-lint.run/) v2.

```sh
make build   # build bin/astral-sentineld and bin/astral-sentinelctl
make test    # run the unit tests
make lint    # run golangci-lint
make check-examples  # validate the example configs
make         # list every target
```

## Configuration

The config is a YAML file with `version: 1` at the top. The default preset,
`examples/astral-sentinel.yaml`, is the five-level ladder (warn, throttle,
lock_clocks, pause, poweroff) to copy and edit. Its thresholds are proposals,
not calibrated values, and power-off ships unarmed
(`settings.poweroff.armed: false`).

The file never holds a secret. A plugin key ending in `_env` names the
environment variable that holds the value, for example `token_env: TG_TOKEN`.

Check a file without starting the daemon:

```sh
astral-sentineld check /path/to/config.yaml
```

It prints `<file>: ok` and exits 0, or prints each problem with its field path
(for example `rules[1].above`) and exits 1. It also fails when an environment
variable the file names is unset or empty.
