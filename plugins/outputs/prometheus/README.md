# prometheus output

Serves the daemon's readings and status on `/metrics` in the Prometheus text
format. The format is written by hand, so the plugin adds no dependency. It
implements `plugin.Output`, `plugin.Starter`, `plugin.HealthChecker` and
`plugin.SampleSink`.

```yaml
outputs:
  - type: prometheus
    listen: 127.0.0.1:9101   # default
```

| Option | Default | Meaning |
| --- | --- | --- |
| `listen` | `127.0.0.1:9101` | `host:port`, port 1 to 65535. `0.0.0.0`, `::` or an empty host are allowed when written, with a logged warning: there is no authentication or TLS. |
| `min_level` | none | Accepted and ignored. Samples are never filtered. |

Only `GET` and `HEAD` on `/metrics` are served. Other paths answer 404, other
methods 405. If the port is taken, `Start` fails and the host marks this
output failed while the daemon keeps running.

## Feeding

The daemon calls `Observe(plugin.Snapshot)` once per tick on every output
that implements `plugin.SampleSink` (`host.SampleSinks()`). `Observe` stores
the snapshot and returns; a scrape renders a copy, so a slow scraper never
blocks the loop. `Handle` follows `level_change` and `recovery` events and
counts events by kind.

## Series

All value series are gauges. A metric that is absent from a snapshot is absent
from the output, never 0. Units are in `# HELP`, not in names.

| Source | Series |
| --- | --- |
| `Values["gpu.pin<N>.<field>"]` | `astral_gpu_pin_<field>{pin="<N>"}` |
| any other `Values["a.b.c"]` | `astral_a_b_c` (lowercase, every character outside `[a-z0-9]` becomes `_`) |
| Level | `astral_level` (0 to 5), `astral_level_info{name}` 1 |
| Mode | `astral_mode{mode}`: 1 for the current mode, 0 for `host`, `vm`, `switching` |
| Sources | `astral_source_state{source,state}` (1 for the current state), `astral_source_degraded{source}`, `astral_source_read_errors_total{source}`, `astral_source_read_timeouts_total{source}` |
| Loop | `astral_loop_ticks_total`, `astral_loop_overruns_total`, `astral_loop_dropped_events_total`, `astral_loop_latency_seconds` (summary: `_sum`, `_count`), `astral_loop_latency_last_seconds`, `astral_loop_latency_max_seconds` |
| Plugins | `astral_plugin_errors_total{kind,type,reason}`, reason is `error`, `panic`, `timeout` or `dropped` |
| Exporter | `astral_snapshot_timestamp_seconds` (0 before the first snapshot), `astral_events_total{kind}` |

If two names map to the same series, the first in sorted order is written. A
value never replaces one of the series above.

## Grafana

`grafana/astral-sentinel.json` is a dashboard for these series. Import it in
Grafana and pick the Prometheus data source in the `DS_PROMETHEUS` variable.
A test checks that every `astral_` name it uses is written by the plugin.
