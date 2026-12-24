# Changelog

Versions follow [semantic versioning](https://semver.org). During 0.x, a minor version may
change the configuration or the behavior: read its notes before an upgrade.

## Unreleased

First version. It can replace vmalert, Prometheus Alertmanager, or both:

- evaluation of alerting and recording rules written for Prometheus or vmalert, on
  VictoriaMetrics, VictoriaLogs and Prometheus;
- alerts sent to an existing Alertmanager, or routed, grouped and notified directly with
  the configuration file of an Alertmanager;
- ten channels: Discord, email, Google Chat, Gotify, Microsoft Teams, ntfy, Rocket.Chat,
  Slack, Telegram and webhooks;
- silences and inhibition, with the API of Alertmanager, which `amtool` can use;
- ba-ui, a web interface to see the alerts, the rules, the health of the data sources and
  the notifiers, and to manage the silences;
- several instances that share the silences and notify only once;
- state kept across restarts, reload without interruption, metrics;
- binaries, Debian and RPM packages, and a Docker image.

Known limits: no authentication of the API and of the web interface.
