# smokeping_prober (fork): median-relative latency

Fork of [SuperQ/smokeping_prober](https://github.com/SuperQ/smokeping_prober)
based on commit `234d0bf`. Everything upstream does still works; this fork adds:

- a per-host **streaming median** of RTT;
- a **ratio histogram** of RTT / median, so paths with very different base
  latency can be compared on one scale;
- a reworked **config format** with per-host overrides and label merging.

## Why

A plain RTT histogram with absolute buckets is coarse for short, stable paths:
a 47 ms path with +-0.5 ms jitter lands entirely in one 40-50 ms bucket.
This fork splits the signal in two, like AC/DC coupling on an oscilloscope:

- **median** (slow, "DC"): route changes, peak-hour drift, slow degradation;
- **ratio histogram** (fast, "AC"): jitter, queueing, spikes, relative to the
  path's own baseline.

Absolute values can be recovered per path as `median * ratio`.

## Configuration

```yaml
targets:
  - name: uplinks
    interval: 1s
    median_horizon: 5m
    median_warmup: 30s
    labels:
      region: Europe
      src: Bucharest
    hosts:
      - host: 185.45.247.229
        labels:
          isp: Wnet
          city: Warsaw
      - host: 89.250.195.77
        interval: 500ms
        tos: 0
        labels:
          isp: Starnet
          city: Warsaw
```

Every probe parameter can be set on the group and overridden on a host.
Resolution order: built-in default -> group -> host.

| key              | default | notes                                          |
|------------------|---------|------------------------------------------------|
| `interval`       | `1s`    | ping interval                                  |
| `network`        | `ip`    | `ip`, `ip4`, `ip6`                             |
| `protocol`       | `icmp`  | `icmp` (privileged) or `udp`                   |
| `size`           | `56`    | 24..65535 bytes                                |
| `source`         | (auto)  | source address                                 |
| `tos`            | `0`     | an explicit `0` on a host overrides the group  |
| `median_horizon` | `5m`    | time for the median to follow a 2x RTT change; must be >= 10 intervals |
| `median_warmup`  | `30s`   | exact-median phase after start/reload (min 5 samples) |
| `labels`         | -       | merged key by key, host value wins on conflict |

Label names are collected from all resolved hosts, so a label set only on a
host is exported too (other hosts get it with an empty value).

The config is parsed in **strict mode**: unknown keys are errors. A config that
fails parsing or validation is rejected on reload and the previous config keeps
running (`smokeping_prober_config_last_reload_successful` = 0); at startup the
prober exits. When adding new keys, roll out the binary before the config.

Hosts on the command line are no longer used; use the config file.

## Median estimator

- **Warm-up:** the first `median_warmup / interval` replies are kept and the
  median is their exact median (upper middle for an even count).
- **Streaming:** no samples are stored. Each reply moves the estimate up or
  down by a fixed factor `exp(ln2 * interval / horizon)` (about 0.23% per
  sample at 1s / 5m). Only the sign of the deviation matters, so a single
  outlier moves it by one step.
- Lost packets do not affect the median. On reload the state is reset and
  warm-up starts again.
- After a fast drop in RTT (route change to a shorter path, end of congestion)
  the median lags, so the ratio histogram fills its lower buckets (< 1.0)
  until the median catches up. This is expected.

## Metrics

New:

| metric | type | meaning |
|--------|------|---------|
| `smokeping_response_median_seconds` | gauge | current median; appears with the first reply (shown during warm-up too) |
| `smokeping_response_ratio` | histogram | RTT / median before the sample; written only after warm-up |

Unchanged: `smokeping_response_duration_seconds`, `smokeping_requests_total`,
TTL, duplicates, errors. Use the RTT histogram for packet loss
(`requests_total - response_duration_seconds_count`), not the ratio histogram:
its count is smaller by the warm-up samples.

Flags:

- `--ratio-buckets` (default
  `0.5,0.7,0.8,0.9,0.95,0.97,0.98,0.99,1.0,1.01,1.02,1.03,1.05,1.1,1.2,1.3,1.5,2,3,5`)
- `--buckets` default changed to
  `0.01,0.02,0.03,0.04,0.05,0.075,0.1,0.15,0.2,0.25,0.3,0.4,0.5,0.75,1.0,1.5`

## PromQL examples

```promql
# p99 deviation from the median, per path
histogram_quantile(0.99,
  sum by (name, le) (rate(smokeping_response_ratio_bucket[5m])))

# same in seconds (approximate, per path only)
histogram_quantile(0.99,
  sum by (name, le) (rate(smokeping_response_ratio_bucket[5m])))
  * on (name) smokeping_response_median_seconds

# share of replies more than 1.5x above the median
1 - sum by (name) (rate(smokeping_response_ratio_bucket{le="1.5"}[5m]))
  / sum by (name) (rate(smokeping_response_ratio_count[5m]))

# slow drift: median now vs a day ago
smokeping_response_median_seconds
  / smokeping_response_median_seconds offset 1d
```

The median is a gauge: use it directly or with `delta()`/`deriv()`, never
with `rate()`/`increase()`.

## Code layout

| file | what |
|------|------|
| `median.go` | `medianEstimator`, stdlib only |
| `collector.go` | `medianTracker` interface, new metrics, `observeMedian()` in `OnRecv` |
| `config/config.go` | `ProbeSettings`, resolution, validation, strict parsing |
| `main.go` | `prepare()` builds pingers and estimators from resolved probes |

Tests: `go test -race ./...` (`median_test.go`, `collector_test.go`,
`config/config_test.go`).
