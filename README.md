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

## Install

The daemon runs as a root systemd service (it needs root for sysfs, NVML and
power-off). `make install` builds the binaries and installs:

| Path                                           | Mode | Notes                      |
| ---------------------------------------------- | ---- | -------------------------- |
| `/usr/local/bin/astral-sentineld`              | 0755 | the daemon                 |
| `/usr/local/bin/astral-sentinelctl`            | 0755 | the client                 |
| `/etc/systemd/system/astral-sentineld.service` | 0644 | the unit                   |
| `/etc/astral-sentinel/astral-sentinel.yaml`    | 0644 | config, only if absent     |
| `/etc/astral-sentinel/env`                     | 0600 | secrets, only if absent    |
| `/etc/astral-sentinel/env.example`             | 0644 | refreshed on every install |

`make install` builds first, so run it where root can find the Go toolchain
and gcc, for example `sudo env PATH="$PATH" make install`. `DESTDIR` is
honoured for every path: `make install DESTDIR=/tmp/stage` stages a tree.

### First run

1. Fill in the secrets. Names are in `/etc/astral-sentinel/env`:
   `KUMA_PUSH_URL`, `TG_TOKEN`, `TG_CHAT`. The file is root-only: keep it 0600.
2. Review `/etc/astral-sentinel/astral-sentinel.yaml`. Power-off ships unarmed
   (`settings.poweroff.armed: false`); leave it that way until the thresholds
   are calibrated on your host.
3. Check the config and the secrets without starting the daemon. `systemd-run`
   reads the env file the way the unit does (it is not shell input):
   `sudo systemd-run --wait --pipe -p EnvironmentFile=/etc/astral-sentinel/env /usr/local/bin/astral-sentineld check /etc/astral-sentinel/astral-sentinel.yaml`
4. Load and start the unit:
   `sudo systemctl daemon-reload && sudo systemctl enable --now astral-sentineld`

The unit runs `check` before it starts, so an invalid config or an empty
secret stops the start. Until the daemon's `run` command lands, the binary
exits with "not implemented yet" and the unit cannot run for real.

### Uninstall

```sh
sudo systemctl disable --now astral-sentineld
sudo make uninstall          # removes the binaries and the unit
sudo make uninstall PURGE=1  # also removes /etc/astral-sentinel (config and secrets)
```

Uninstall keeps `/etc/astral-sentinel` by default, so a later reinstall picks
up your config and secrets.

### Upgrade

1. `sudo systemctl stop astral-sentineld`
2. `sudo env PATH="$PATH" make install`. Your config and env are not changed.
3. Diff `/etc/astral-sentinel/env.example` and `examples/astral-sentinel.yaml`
   from the new checkout against your own copies, and add any new names or keys.
4. `sudo systemctl daemon-reload`
5. `sudo systemd-run --wait --pipe -p EnvironmentFile=/etc/astral-sentinel/env /usr/local/bin/astral-sentineld check /etc/astral-sentinel/astral-sentinel.yaml`
6. `sudo systemctl start astral-sentineld`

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
