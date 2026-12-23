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
> **Early development.** bealerted does not evaluate rules or send alerts yet.
> Do not rely on it for monitoring.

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

- Expressions are checked as [MetricsQL](https://docs.victoriametrics.com/victoriametrics/metricsql/),
  which accepts nearly all of PromQL, but not its experimental syntax.
- Templates in labels and annotations are not checked yet.
- Groups of type `graphite` and `vlogs` are not supported.

When Prometheus and vmalert disagree, bealerted refuses what would be ignored:
`for`, `keep_firing_for` and `annotations` in a recording rule, and a rule
defined twice in a group.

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
