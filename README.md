# bealerted

[![CI](https://github.com/bealerted/bealerted/actions/workflows/ci.yml/badge.svg)](https://github.com/bealerted/bealerted/actions/workflows/ci.yml)
[![License: AGPL v3](https://img.shields.io/badge/license-AGPL--3.0--or--later-blue.svg)](LICENSE)

[Website](https://bealerted.github.io)

Open source alerting for Prometheus and VictoriaMetrics. bealerted aims to be
an alternative to both
[vmalert](https://docs.victoriametrics.com/victoriametrics/vmalert/) and
[Prometheus Alertmanager](https://github.com/prometheus/alertmanager), with
additional features.

> [!WARNING]
> **Early development.** bealerted evaluates alerting rules but does not send
> notifications yet. Do not rely on it for monitoring.

## Goals

- Evaluate alerting rules against Prometheus and VictoriaMetrics.
- Group, deduplicate, route and silence alerts, then send notifications.
- Go beyond what vmalert and Alertmanager offer. The list is still open:
  [share your ideas](https://github.com/bealerted/bealerted/issues).

## Fully open source

bealerted is open source, not open core: there is no paid edition, and no
feature is held back for one.

## Build from source

Requires Go 1.26 or later, `make` and `git`.

```sh
git clone https://github.com/bealerted/bealerted.git
cd bealerted
make build
./bin/bealerted version
```

Run `make` to list the available targets.

## Check rule files

`bealerted check` reads rule files written for Prometheus or vmalert and reports
every problem with its position:

```console
$ ./bin/bealerted check 'rules/*.yml'
rules/db.yml:7:15: group "db": rule "HighLoad": invalid expr: ...
rules/api.yml: valid, groups: 2, rules: 14
```

It exits with 1 if a file is invalid, so that it can run in CI.

Current limits:

- Templates in labels and annotations are not checked yet.
- Groups of type `graphite` are not supported.

When Prometheus and vmalert disagree, bealerted refuses what would be ignored:
`for`, `keep_firing_for` and `annotations` in a recording rule, and a rule
defined twice in a group.

## Data sources

The configuration file lists the servers to query. At least one is required, and
each one has a unique name and a type:

| Type              | Server          | Query language |
| ----------------- | --------------- | -------------- |
| `victoriametrics` | VictoriaMetrics | [MetricsQL](https://docs.victoriametrics.com/victoriametrics/metricsql/) |
| `victorialogs`    | VictoriaLogs    | [LogsQL](https://docs.victoriametrics.com/victorialogs/logsql/), with a `stats` pipe |
| `prometheus`      | Prometheus      | [PromQL](https://prometheus.io/docs/prometheus/latest/querying/basics/) |

```yaml
datasources:
  - name: metrics
    type: victoriametrics
    url: https://metrics.example.com:8428
    basic_auth:
      username: bealerted
      password_file: /etc/bealerted/metrics-password
  - name: logs
    type: victorialogs
    url: http://localhost:9428
```

Optional settings of a data source:

| Setting | Description |
| ------- | ----------- |
| `timeout` | Maximum duration of a query, `30s` by default |
| `headers` | List of HTTP headers, such as `"AccountID: 1"` |
| `basic_auth` | `username`, and `password` or `password_file` |
| `bearer_token` or `bearer_token_file` | Bearer authentication |
| `tls` | `ca_file`, `cert_file`, `key_file`, `server_name`, `insecure_skip_verify` |

`%{NAME}` is replaced with the environment variable `NAME`, in the configuration
and in the rules.

A rule group selects its data source by name:

```yaml
groups:
  - name: api
    datasource: logs
    interval: 1m
    rules:
      - alert: TooManyErrors
        expr: 'error | stats by (host) count() errors | filter errors:>10'
```

Existing files work without `datasource` if there is no ambiguity: groups with
`type: vlogs` use the only `victorialogs` source, the others use the only metrics
source. If several sources match, `datasource` is required. This field is
specific to bealerted: vmalert and Prometheus refuse it.

With the configuration, expressions are checked in the language of their data
source:

```sh
./bin/bealerted check --config bealerted.yml 'rules/*.yml'
```

Without it, metrics are checked as MetricsQL, which accepts nearly all of PromQL.

## Evaluate rules

```sh
./bin/bealerted run --config bealerted.yml 'rules/*.yml'
```

This evaluates the alerting rules and logs when an alert becomes pending, firing
or resolved. It stops on `SIGINT` or `SIGTERM`.

Not supported yet: notifications, templates in labels and annotations, recording
rules, and keeping the state of the alerts across restarts.

Groups without an `interval` use `evaluation_interval` from the configuration,
`1m` by default. The defaults of `eval_delay` and `eval_alignment` follow the
original tools: `30s` and `true` for VictoriaMetrics and VictoriaLogs, `0s` and
`false` for Prometheus.

Some behaviors to know:

- When a query fails, alerts stay as they are: an unavailable data source never
  resolves an alert. A partial result can start alerts, but not end them.
- When a rule exceeds the `limit` of its group, alerts also stay as they are,
  whereas Prometheus and vmalert drop all of them.
- As in vmalert, alerts have an `alertgroup` label, and a label of the series
  that the rule replaces is kept with the prefix `exported_`.

## Contributing

Contributions are welcome: see [CONTRIBUTING.md](CONTRIBUTING.md) and the
[code of conduct](CODE_OF_CONDUCT.md). AI-assisted contributions are explicitly
[allowed](CONTRIBUTING.md#use-of-ai). To report a vulnerability, follow the
[security policy](SECURITY.md) instead of opening an issue.

## License

bealerted is free software, licensed under the
[GNU Affero General Public License](LICENSE), version 3 or (at your option)
any later version.

bealerted is an independent project, not affiliated with Prometheus or
VictoriaMetrics.
