# Changelog

Versions follow [semantic versioning](https://semver.org). During 0.x, a minor version may
change the configuration or the behavior: read its notes before an upgrade.

## Unreleased

- All the channels of Alertmanager 0.35 are available. The new ones are Amazon SNS,
  incident.io, Jira, Mattermost, Opsgenie, PagerDuty, Pushover, Splunk On-Call (VictorOps),
  Webex and WeChat.
- Nine channels that Alertmanager does not have: Apprise, DingTalk, Lark / Feishu, LINE,
  Matrix, Nextcloud Talk, Signal, SMS (Free Mobile, OVHcloud and Twilio) and Zulip.

## 0.1.0 - 2026-12-24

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

Known limits:

- the API and the web interface have no authentication and no TLS: bealerted only listens on
  `localhost` by default, put a reverse proxy in front of it to open it to other machines;
- the channels that are not in the list above, such as PagerDuty or Opsgenie, give an error;
- from vmalert, template files, relabeling of the alerts, replay and discovery of the
  Alertmanagers are not supported.

bealerted is young: do not rely on it alone for monitoring. The
[migration guide](https://bealerted.github.io/docs/migration.html) explains how to try it next
to your current tools.
