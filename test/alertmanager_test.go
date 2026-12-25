package test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/alertmanager/alert"
	"github.com/prometheus/alertmanager/template"
	"github.com/prometheus/common/model"

	"github.com/bealerted/bealerted/internal/alertmanager"
	"github.com/bealerted/bealerted/internal/cli"
)

// inReceiver returns a configuration whose receiver has the given channels. The
// global settings may be empty.
func inReceiver(global, channels string) string {
	return "global: {" + global + "}\nroute: {receiver: a}\nreceivers:\n  - name: a\n    " + channels + "\n"
}

func parseAlertmanager(t *testing.T, content string) *alertmanager.Config {
	t.Helper()
	c, err := alertmanager.Parse("/etc/am/am.yml", []byte(content))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return c
}

func TestAlertmanagerRoutes(t *testing.T) {
	c := parseAlertmanager(t, `
global: {resolve_timeout: 3m}
time_intervals: [{name: work, time_intervals: [{times: [{start_time: '09:00', end_time: '17:00'}], weekdays: ['monday:friday'], location: Europe/Paris}]}]
mute_time_intervals: [{name: off}]
route:
  receiver: all
  group_by: [alertname]
  group_wait: 10s
  labels: {team: '{{ .GroupLabels.team }}'}
  routes:
    - matchers: ['a="b"', 'c!=d, e=~"f|g"', '"with space"=x']
      receiver: other
      group_by: ['...']
      continue: true
      mute_time_intervals: [work, off]
      labels: {x: y}
      routes: [{active_time_intervals: [work]}]
    - {match: {service: db}, match_re: {env: prod|staging}, group_by: [], group_interval: 1m, repeat_interval: 1d}
receivers: [{name: all, labels: {owner: me}}, {name: other}]
inhibit_rules:
  - {name: n, source_matchers: [severity=critical], target_matchers: ['severity=~"warning|info"'], equal: [alertname]}
  - {source_match: {a: b}, target_match_re: {c: d.*}}
`)
	if c.ResolveTimeout != 3*time.Minute || c.Route.Count() != 4 || len(c.Receivers) != 2 || c.Receivers[0].Labels["owner"] != "me" {
		t.Errorf("configuration = %+v", c)
	}
	root, first, second := c.Route, c.Route.Routes[0], c.Route.Routes[1]
	if root.GroupWait != 10*time.Second || root.GroupInterval != 5*time.Minute || root.RepeatInterval != 4*time.Hour || !reflect.DeepEqual(root.GroupBy, []string{"alertname"}) {
		t.Errorf("first route = %+v", root)
	}
	if first.Receiver != "other" || !first.GroupByAll || !first.Continue || first.GroupWait != 10*time.Second ||
		!reflect.DeepEqual(first.MuteTimeIntervals, []string{"work", "off"}) ||
		!reflect.DeepEqual(first.Labels, map[string]string{"team": "{{ .GroupLabels.team }}", "x": "y"}) || len(root.Labels) != 1 {
		t.Errorf("route = %+v", first)
	}
	child := first.Routes[0]
	if child.Receiver != "other" || !child.GroupByAll || child.Continue || len(child.Matchers) > 0 || len(child.MuteTimeIntervals) > 0 || child.Labels["x"] != "y" {
		t.Errorf("child = %+v", child)
	}
	if second.Receiver != "all" || second.GroupByAll || len(second.GroupBy) != 0 || second.GroupInterval != time.Minute || second.RepeatInterval != 24*time.Hour {
		t.Errorf("second route = %+v", second)
	}
	for _, tt := range []struct {
		labels        model.LabelSet
		first, second bool
	}{
		{model.LabelSet{"a": "b", "e": "f", "with space": "x"}, true, false},
		{model.LabelSet{"a": "b", "c": "d", "e": "f", "with space": "x"}, false, false},
		{model.LabelSet{"a": "b", "e": "ff", "with space": "x"}, false, false},
		{model.LabelSet{"service": "db", "env": "staging"}, false, true},
		{model.LabelSet{"service": "db", "env": "staging2"}, false, false},
	} {
		if got := first.Matchers.Matches(tt.labels); got != tt.first {
			t.Errorf("first route matches %v: %t", tt.labels, got)
		}
		if got := second.Matchers.Matches(tt.labels); got != tt.second {
			t.Errorf("second route matches %v: %t", tt.labels, got)
		}
	}
	rule := c.InhibitRules[0]
	if rule.Name != "n" || rule.Source.String() != `{severity="critical"}` || rule.Target.String() != `{severity=~"warning|info"}` || !reflect.DeepEqual(rule.Equal, []string{"alertname"}) {
		t.Errorf("rule = %+v", rule)
	}
	if rule := c.InhibitRules[1]; rule.Source.String() != `{a="b"}` || rule.Target.String() != `{c=~"d.*"}` {
		t.Errorf("rule = %+v", rule)
	}
	work := c.TimeIntervals["work"][0]
	// It is 16:30, then 17:30 in Paris.
	if !work.ContainsTime(time.Date(2026, 7, 1, 14, 30, 0, 0, time.UTC)) || work.ContainsTime(time.Date(2026, 7, 1, 15, 30, 0, 0, time.UTC)) {
		t.Errorf("interval = %+v", work)
	}
	if off, ok := c.TimeIntervals["off"]; !ok || len(off) != 0 {
		t.Errorf("intervals = %v", c.TimeIntervals)
	}
}

// Alertmanager has two formats of matchers, and keeps the meaning of the old one.
func TestAlertmanagerMatchers(t *testing.T) {
	for text, want := range map[string]string{
		`a="b"`:           `{a="b"}`,
		`{a=b,c!~"d.*",}`: `{a="b",c!~"d.*"}`,
		`a=x y`:           `{a="x y"}`,
		`a="\x62"`:        `{a="\\x62"}`,
		`é="b"`:           `{é="b"}`,
		`a=`:              `{a=""}`,
	} {
		c := parseAlertmanager(t, "route: {receiver: a, group_by: ['...'], routes: [{group_by: [], matchers: ['"+text+"']}]}\nreceivers: [{name: a}]\n")
		if got := c.Route.Routes[0].Matchers.String(); got != want {
			t.Errorf("%s: %s, want %s", text, got, want)
		}
		if c.Route.Routes[0].GroupByAll {
			t.Error("an empty group_by keeps the value of the parent")
		}
	}
}

func TestAlertmanagerChannels(t *testing.T) {
	c := parseAlertmanager(t, `
global:
  http_config: {proxy_url: 'http://proxy:3128', basic_auth: {username: u, password_file: pw}}
  smtp_smarthost: mail:587
  smtp_from: from@example.org
  smtp_auth_username: user
  smtp_auth_password: pass
  smtp_require_tls: false
  slack_api_url: https://hooks.example.org/x
  telegram_bot_token: bot
  rocketchat_token: token
  rocketchat_token_id_file: /run/id
route: {receiver: a}
receivers:
  - name: a
    discord_configs: [{webhook_url: 'https://d/x', title: null, http_config: {follow_redirects: false}}, {webhook_url_file: f, send_resolved: false}]
    email_configs:
      - {to: a@example.org, headers: {subject: s}, threading: {enabled: true, thread_by_date: daily}}
      - {to: b@example.org, from: me@example.org, smarthost: 'other:25', auth_password_file: file, require_tls: true, hello: h, html: ''}
    msteams_configs: [{webhook_url: 'https://t/x', summary: s}]
    msteamsv2_configs: [{webhook_url: 'https://t/y', http_config: {enable_http2: false}}]
    rocketchat_configs: [{channel: '#a', fields: [{title: t, short: true}], actions: [{type: button, imageurl: i}]}]
    slack_configs:
      - {channel: '#a', fields: [{title: t, value: v}], actions: [{type: button, text: t, url: u, name: n}, {type: button, text: t, name: n, confirm: {text: sure}}]}
      - {app_token_file: app, update_message: true}
    telegram_configs: [{chat_id: -100123, timeout: 5s}, {chat_id_file: f, bot_token: other}]
    webhook_configs: [{url: 'https://w/{{ .Receiver }}', max_alerts: 3, payload: {a: ['{{ .Status }}', 1]}}]
`)
	r := c.Receivers[0]

	d := r.Discord[0]
	if d.WebhookURL.String() != "https://d/x" || d.Title != "" || !strings.Contains(d.Message, "discord.default.message") || !d.SendResolved ||
		d.HTTP.FollowRedirects || d.HTTP.BasicAuth != nil || d.HTTP.ProxyURL.URL != nil {
		t.Errorf("Discord = %+v", d)
	}
	if d := r.Discord[1]; d.WebhookURLFile != "f" || d.SendResolved || d.HTTP.BasicAuth.PasswordFile != "/etc/am/pw" || !d.HTTP.FollowRedirects {
		t.Errorf("Discord = %+v", d)
	}
	e := r.Email[0]
	if e.From != "from@example.org" || e.Smarthost != "mail:587" || e.AuthUsername != "user" || e.AuthPassword != "pass" || *e.RequireTLS || e.Hello != "localhost" ||
		e.SendResolved || !reflect.DeepEqual(e.Headers, map[string]string{"Subject": "s"}) || e.ThreadByDate != "daily" || !strings.Contains(e.HTML, "email.default.html") {
		t.Errorf("email = %+v", e)
	}
	e = r.Email[1]
	if e.From != "me@example.org" || e.Smarthost != "other:25" || e.AuthPassword != "" || e.AuthPasswordFile != "file" || !*e.RequireTLS || e.Hello != "h" || e.HTML != "" {
		t.Errorf("email = %+v", e)
	}
	if m := r.MSTeams[0]; m.Summary != "s" || !strings.Contains(m.Text, `"msteams.default.text"`) || m.HTTP.BasicAuth == nil {
		t.Errorf("Teams = %+v", m)
	}
	if m := r.MSTeamsV2[0]; !strings.Contains(m.Text, `"msteamsv2.default.text"`) || m.HTTP.ProxyURL.String() != "http://proxy:3128" || m.HTTP.BasicAuth != nil {
		t.Errorf("Teams = %+v", m)
	}
	if m := r.RocketChat[0]; m.APIURL.String() != "https://open.rocket.chat/" || m.Token != "token" || m.TokenIDFile != "/run/id" || !*m.Fields[0].Short || m.Actions[0].ImageURL != "i" {
		t.Errorf("Rocket.Chat = %+v", m)
	}
	s := r.Slack[0]
	if s.APIURL.String() != "https://hooks.example.org/x" || s.SendResolved || s.Fields[0].Value != "v" || s.Actions[0].Name != "" || s.Actions[1].Confirm.Text != "sure" {
		t.Errorf("Slack = %+v", s)
	}
	s = r.Slack[1]
	if s.APIURL.String() != "https://slack.com/api/chat.postMessage" || s.HTTP.Authorization.CredentialsFile != "/etc/am/app" {
		t.Errorf("Slack = %+v", s)
	}
	if r.Slack[0].HTTP.Authorization != nil || r.Webhook[0].HTTP.Authorization != nil {
		t.Error("the token of an app is given to another channel")
	}
	if m := r.Telegram[0]; m.BotToken != "bot" || m.ChatID != -100123 || m.Timeout != 5*time.Second || m.ParseMode != "HTML" || m.APIURL.String() != "https://api.telegram.org" {
		t.Errorf("Telegram = %+v", m)
	}
	if m := r.Telegram[1]; m.BotToken != "other" || m.ChatIDFile != "f" {
		t.Errorf("Telegram = %+v", m)
	}
	w := r.Webhook[0]
	if w.URL != "https://w/{{ .Receiver }}" || w.MaxAlerts != 3 || !reflect.DeepEqual(w.Payload, map[string]any{"a": []any{"{{ .Status }}", 1}}) {
		t.Errorf("webhook = %+v", w)
	}
}

func TestAlertmanagerOwnChannels(t *testing.T) {
	c := parseAlertmanager(t, `
global: {gotify_url: 'https://gotify', gotify_token: app, ntfy_token_file: /run/ntfy}
route: {receiver: a}
receivers:
  - name: a
    googlechat_configs: [{webhook_url: 'https://chat/x?key=k', thread_key: '{{ .GroupKey }}'}]
    gotify_configs: [{priority: 8, markdown: true}, {url: 'https://other', token_file: f, priority: '{{ if .Alerts }}1{{ end }}', send_resolved: false}]
    ntfy_configs:
      - {topic: alerts, click_url: 'https://runbook'}
      - {topic: '{{ .Receiver }}', url: 'https://ntfy.example.org', priority: high, tags: a}
      - {topic: a, token: own}
      - {topic: a, http_config: {basic_auth: {username: u, password: p}}}
`)
	r := c.Receivers[0]
	if g := r.GoogleChat[0]; g.WebhookURL.String() != "https://chat/x?key=k" || g.ThreadKey != "{{ .GroupKey }}" || !g.SendResolved || g.HTTP == nil {
		t.Errorf("Google Chat = %+v", g)
	}
	if g := r.Gotify[0]; g.URL.String() != "https://gotify" || g.Token != "app" || g.Priority != "8" || !g.Markdown || !g.SendResolved {
		t.Errorf("Gotify = %+v", g)
	}
	if g := r.Gotify[1]; g.URL.String() != "https://other" || g.Token != "" || g.TokenFile != "f" || g.SendResolved {
		t.Errorf("Gotify = %+v", g)
	}
	n := r.Ntfy
	if n[0].URL.String() != "https://ntfy.sh" || n[0].HTTP.Authorization.CredentialsFile != "/run/ntfy" || n[0].Priority != "default" || n[0].ClickURL != "https://runbook" {
		t.Errorf("ntfy = %+v", n[0])
	}
	if n[1].URL.String() != "https://ntfy.example.org" || n[1].HTTP.Authorization != nil || n[1].Priority != "high" || n[1].Tags != "a" {
		t.Errorf("the global token is given to another server: %+v", n[1])
	}
	if a := n[2].HTTP.Authorization; string(a.Credentials) != "own" || a.CredentialsFile != "" {
		t.Errorf("ntfy = %+v", a)
	}
	if n[3].HTTP.Authorization != nil || n[3].HTTP.BasicAuth.Username != "u" {
		t.Errorf("ntfy = %+v", n[3])
	}
}

// The secrets of global are only for the server of global.
func TestAlertmanagerGlobalSecrets(t *testing.T) {
	c := parseAlertmanager(t, `
global:
  http_config: {basic_auth: {username: u, password: p}}
  matrix_url: https://matrix
  matrix_access_token_file: /run/matrix
  zulip_url: https://zulip
  zulip_bot_email: bot@zulip
  zulip_api_key: key
  signal_url: https://signal
  signal_number: '+331'
  nextcloud_url: https://cloud
  nextcloud_username: bot
  nextcloud_password: pass
  apprise_url: https://apprise
  line_access_token: line
route: {receiver: a}
receivers:
  - name: a
    matrix_configs: [{room: '#a:b'}, {room: '!a', url: 'https://matrix/x', access_token: own}]
    zulip_configs: [{channel: a}, {channel: a, bot_email: other, api_key: own}]
    signal_configs: [{to: a}]
    nextcloudtalk_configs: [{conversation: a}, {conversation: a, bot_secret: b}]
    apprise_configs: [{key: a}]
    line_configs: [{to: a}]
    sms_configs: [{ovh: {service_name: a, application_key: b, application_secret: c, consumer_key: d}, to: '+1'}]
`)
	r := c.Receivers[0]
	if m := r.Matrix[0]; m.URL.String() != "https://matrix" || m.HTTP.Authorization.CredentialsFile != "/run/matrix" || m.HTTP.BasicAuth != nil || m.MessageType != "text" {
		t.Errorf("Matrix = %+v", m)
	}
	if m := r.Matrix[1]; m.URL.String() != "https://matrix/x" || string(m.HTTP.Authorization.Credentials) != "own" || m.HTTP.Authorization.CredentialsFile != "" {
		t.Errorf("Matrix = %+v", m)
	}
	if z := r.Zulip; z[0].BotEmail != "bot@zulip" || z[0].APIKey != "key" || z[1].BotEmail != "other" || z[1].APIKey != "own" {
		t.Errorf("Zulip = %+v", z)
	}
	if s := r.Signal[0]; s.URL.String() != "https://signal" || s.Number != "+331" {
		t.Errorf("Signal = %+v", s)
	}
	if n := r.NextcloudTalk; n[0].Username != "bot" || n[0].Password != "pass" || n[1].Username != "" || n[1].Password != "" {
		t.Errorf("Nextcloud Talk = %+v", n)
	}
	if r.Apprise[0].URL.String() != "https://apprise" || string(r.Line[0].HTTP.Authorization.Credentials) != "line" {
		t.Errorf("Apprise = %+v, LINE = %+v", r.Apprise[0], r.Line[0])
	}
	if s := r.SMS[0]; s.OVH.Endpoint != "ovh-eu" || s.MaxLength != 459 || s.Twilio != nil || s.FreeMobile != nil {
		t.Errorf("SMS = %+v", s)
	}

	const global = "matrix_url: 'https://a', matrix_access_token: secret, zulip_url: 'https://a', zulip_bot_email: a, zulip_api_key: secret, nextcloud_url: 'https://a', nextcloud_username: a, nextcloud_password: secret"
	for _, channel := range []string{
		"matrix_configs: [{url: 'https://b', room: '!a'}]", "matrix_configs: [{url: 'http://a', room: '!a'}]",
		"zulip_configs: [{url: 'https://b', bot_email: a, channel: a}]", "zulip_configs: [{bot_email: b, channel: a}]",
		"nextcloudtalk_configs: [{url: 'https://b', username: a, conversation: a}]", "nextcloudtalk_configs: [{username: b, conversation: a}]",
	} {
		if _, err := alertmanager.Parse("am.yml", []byte(inReceiver(global, channel))); err == nil || !strings.Contains(err.Error(), "required") {
			t.Errorf("%s: the global secret is given to another server or account: %v", channel, err)
		}
	}
}

func TestAlertmanagerMoreChannels(t *testing.T) {
	c := parseAlertmanager(t, `
global:
  http_config: {basic_auth: {username: u, password: p}}
  jira_api_url: https://jira/rest/api/2
  pagerduty_url: https://pagerduty
  opsgenie_api_url: https://opsgenie
  opsgenie_api_key_file: /run/opsgenie
  victorops_api_url: https://victorops
  victorops_api_key: victor
  wechat_api_url: https://wechat
  wechat_api_secret: '{{ .Receiver }}'
  wechat_api_corp_id: corp
  webex_api_url: https://webex
  mattermost_webhook_url_file: /run/mattermost
route: {receiver: a}
receivers:
  - name: a
    incidentio_configs:
      - {url: 'https://a', alert_source_token: t, timeout: 3s, metadata: {a: b}}
      - {url_file: f, http_config: {authorization: {credentials: c}}}
    jira_configs:
      - {project: P, issue_type: Bug, reopen_duration: 1d, summary: s, description: {enable_update: false}, labels: [a], fields: {a: {b: [c]}}}
      - {api_url: 'https://other', api_type: cloud, project: P, issue_type: Bug, summary: null, description: {template: d, enable_update: true}}
    mattermost_configs:
      - {title: null, attachments: [{title: x, fields: [{title: a, value: b}]}], props: {card: c}, priority: {priority: urgent, requested_ack: true}}
      - {webhook_url: 'https://a', text: b, fields: [{title: a, value: b}]}
    opsgenie_configs: [{responders: [{name: a, type: Team}], details: {a: b}}, {api_url: 'https://b', api_key: k, update_alerts: true}]
    pagerduty_configs:
      - {routing_key: '{{ .CommonLabels.key }}', details: {firing: x, mine: [1]}, links: [{href: a}], images: [{src: b}], timeout: 1s}
      - {service_key_file: f, url: 'https://b', source: s}
    pushover_configs: [{user_key: a, token_file: b, retry: 2m, ttl: 1h}]
    sns_configs: [{topic_arn: a, attributes: {a: b}, sigv4: {region: r, role_arn: x, tags: {a: b}, use_fips_sts_endpoint: true, service_name: sns}}]
    victorops_configs: [{routing_key: r, custom_fields: {a: b}}, {routing_key: r, api_key_file: f}]
    webex_configs: [{room_id: r, http_config: {authorization: {credentials: c}}}]
    wechat_configs: [{message_type: null}, {api_secret_file: f, corp_id: other, message_type: markdown, send_resolved: true}]
`)
	r := c.Receivers[0]
	check := func(name string, ok bool, value any) {
		t.Helper()
		if !ok {
			t.Errorf("%s = %+v", name, value)
		}
	}
	i := r.Incidentio
	check("incident.io", i[0].HTTP.Authorization.Credentials == "t" && i[0].HTTP.BasicAuth == nil && i[0].Timeout == 3*time.Second && i[0].Metadata["a"] == "b" && i[0].SendResolved, i[0])
	check("incident.io", i[1].URLFile == "f" && i[1].HTTP.Authorization.Credentials == "c", i[1])
	j := r.Jira
	check("Jira", j[0].APIURL.String() == "https://jira/rest/api/2" && j[0].APIType == "auto" && time.Duration(j[0].ReopenDuration) == 24*time.Hour && j[0].Summary.Template == "s" &&
		strings.Contains(j[0].Description.Template, "jira.default.description") && !*j[0].Description.EnableUpdate && reflect.DeepEqual(j[0].Fields, map[string]any{"a": map[string]any{"b": []any{"c"}}}) &&
		j[0].HTTP.BasicAuth.Username == "u", j[0])
	check("Jira", j[1].APIURL.String() == "https://other" && j[1].Summary.Template == "" && j[1].Description.Template == "d" && *j[1].Description.EnableUpdate, j[1])
	m := r.Mattermost
	check("Mattermost", m[0].WebhookURLFile == "/run/mattermost" && m[0].Title == "" && strings.Contains(m[0].Text, "mattermost.default.text") && m[0].Attachments[0].Fields[0].Value == "b" &&
		m[0].Card == "c" && m[0].Priority.RequestedAck, m[0])
	check("Mattermost", m[1].WebhookURL.String() == "https://a" && m[1].WebhookURLFile == "" && m[1].Text == "b" && m[1].Fields[0].Title == "a", m[1])
	o := r.Opsgenie
	check("Opsgenie", o[0].APIURL.String() == "https://opsgenie" && o[0].APIKeyFile == "/run/opsgenie" && o[0].Responders[0].Type == "team" && o[0].Details["a"] == "b", o[0])
	check("Opsgenie", o[1].APIURL.String() == "https://b" && o[1].APIKey == "k" && o[1].APIKeyFile == "" && o[1].UpdateAlerts, o[1])
	pd := r.PagerDuty
	check("PagerDuty", pd[0].URL.String() == "https://pagerduty" && pd[0].Details["firing"] == "x" && pd[0].Details["num_firing"] == "{{ .Alerts.Firing | len }}" && len(pd[0].Details) == 5 &&
		pd[0].Source == pd[0].Client && pd[0].Links[0].Href == "a" && pd[0].Images[0].Src == "b" && pd[0].Timeout == time.Second, pd[0])
	check("PagerDuty", pd[1].URL.String() == "https://b" && pd[1].Source == "s" && pd[1].ServiceKeyFile == "f" && len(pd[1].Details) == 4, pd[1])
	check("Pushover", r.Pushover[0].Retry == 2*time.Minute && r.Pushover[0].Expire == time.Hour && r.Pushover[0].TTL == time.Hour && r.Pushover[0].SendResolved, r.Pushover[0])
	aws := r.SNS[0].AWS
	check("SNS", aws.Region == "r" && aws.RoleARN == "x" && aws.Tags["a"] == "b" && aws.UseFIPSSTSEndpoint && r.SNS[0].Attributes["a"] == "b", r.SNS[0])
	check("VictorOps", r.VictorOps[0].APIURL.String() == "https://victorops" && r.VictorOps[0].APIKey == "victor" && r.VictorOps[0].MessageType == "CRITICAL", r.VictorOps[0])
	check("VictorOps", r.VictorOps[1].APIKey == "" && r.VictorOps[1].APIKeyFile == "f", r.VictorOps[1])
	check("Webex", r.Webex[0].APIURL.String() == "https://webex" && r.Webex[0].HTTP.Authorization.Credentials == "c", r.Webex[0])
	w := r.WeChat
	check("WeChat", w[0].APIURL.String() == "https://wechat" && w[0].APISecret == "{{ .Receiver }}" && w[0].CorpID == "corp" && w[0].MessageType == "text" && !w[0].SendResolved, w[0])
	check("WeChat", w[1].APISecret == "" && w[1].APISecretFile == "f" && w[1].CorpID == "other" && w[1].SendResolved, w[1])
}

func TestAlertmanagerNullAddresses(t *testing.T) {
	c := parseAlertmanager(t, inReceiver("ntfy_url: , telegram_api_url: , rocketchat_api_url: , slack_app_url: , pagerduty_url: , opsgenie_api_url: , victorops_api_url: , wechat_api_url: , webex_api_url: ",
		"pagerduty_configs: [{routing_key: a}]\n    opsgenie_configs: [{api_key: a}]\n    victorops_configs: [{api_key: a, routing_key: b}]\n    wechat_configs: [{api_secret: a, corp_id: b}]\n"+
			"    webex_configs: [{room_id: a, http_config: {authorization: {credentials: b}}}]\n    ntfy_configs: [{topic: a}]\n    telegram_configs: [{bot_token: a, chat_id: 1}]\n    rocketchat_configs: [{token: a, token_id: b}]\n    slack_configs: [{app_token: a}]"))
	r := c.Receivers[0]
	for i, address := range []*alertmanager.URL{r.Ntfy[0].URL, r.Telegram[0].APIURL, r.RocketChat[0].APIURL, r.Slack[0].APIURL,
		r.PagerDuty[0].URL, r.Opsgenie[0].APIURL, r.VictorOps[0].APIURL, r.WeChat[0].APIURL, r.Webex[0].APIURL} {
		if address == nil {
			t.Errorf("no address for channel %d", i)
		}
	}
}

func TestAlertmanagerOwnTemplates(t *testing.T) {
	alerts := []model.Alert{
		{Labels: model.LabelSet{"alertname": "Up"}, StartsAt: time.Now()},
		{Labels: model.LabelSet{"alertname": "Down"}, StartsAt: time.Now().Add(-time.Hour), EndsAt: time.Now().Add(-time.Minute)},
	}
	list := make([]*alert.Alert, len(alerts))
	for i, a := range alerts {
		list[i] = alert.New(a, time.Now(), false)
	}
	expand := func(templates *template.Template, name string, alerts ...*alert.Alert) string {
		t.Helper()
		data := templates.Data("receiver", model.LabelSet{"alertname": "Up"}, nil, "", alerts...)
		text, err := templates.ExecuteTextString(`{{ template "`+name+`" . }}`, data)
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	templates, err := alertmanager.NewTemplate(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"googlechat.default.text", "gotify.default.message", "ntfy.default.message", "apprise.default.message", "dingtalk.default.message", "feishu.default.message", "line.default.message", "matrix.default.text", "nextcloudtalk.default.message", "signal.default.message", "zulip.default.message"} {
		if text := expand(templates, name, list...); !strings.Contains(text, "Firing:\nLabels:\n - alertname = Up") || !strings.Contains(text, "Resolved:\nLabels:\n - alertname = Down") {
			t.Errorf("%s = %q", name, text)
		}
	}
	for _, name := range []string{"googlechat.default.text", "gotify.default.title", "ntfy.default.title", "apprise.default.title", "dingtalk.default.title", "feishu.default.title", "line.default.message", "matrix.default.html", "nextcloudtalk.default.message", "signal.default.message", "sms.default.message", "zulip.default.message"} {
		if text := expand(templates, name, list[0]); !strings.Contains(text, "[FIRING:1] Up") {
			t.Errorf("%s = %q", name, text)
		}
	}
	if firing, resolved := expand(templates, "ntfy.default.tags", list[0]), expand(templates, "ntfy.default.tags", list[1]); firing != "rotating_light" || resolved != "white_check_mark" {
		t.Errorf("tags = %q, %q", firing, resolved)
	}

	file := writeRules(t, t.TempDir(), "a.tmpl", `{{ define "ntfy.default.title" }}mine{{ end }}`)
	if templates, err = alertmanager.NewTemplate([]string{file}); err != nil || expand(templates, "ntfy.default.title", list[0]) != "mine" {
		t.Errorf("a file does not replace the default template: %v", err)
	}
}

func TestAlertmanagerSlackToken(t *testing.T) {
	c := parseAlertmanager(t, inReceiver("slack_app_token: x", "slack_configs: [{channel: a}, {api_url: 'https://hook'}, {http_config: {authorization: {credentials: y}}, api_url: 'https://slack.com/api/chat.postMessage'}]"))
	s := c.Receivers[0].Slack
	if string(s[0].HTTP.Authorization.Credentials) != "x" || s[1].HTTP.Authorization != nil || s[1].APIURL.String() != "https://hook" || string(s[2].HTTP.Authorization.Credentials) != "y" {
		t.Errorf("Slack = %+v", s)
	}
}

func TestAlertmanagerErrors(t *testing.T) {
	route := func(fields string) string {
		return "receivers: [{name: a}]\ntime_intervals: [{name: x}]\nroute:\n  receiver: a\n  " + fields + "\n"
	}
	receiver := func(channels string) string { return inReceiver("", channels) }
	hook := func(fields string) string { return receiver("webhook_configs: [{url: 'https://a', " + fields + "}]") }
	interval := func(fields string) string {
		return "receivers: [{name: a}]\nroute: {receiver: a}\ntime_intervals: [{name: x, time_intervals: [{" + fields + "}]}]\n"
	}
	inhibit := func(rule string) string {
		return "receivers: [{name: a}]\nroute: {receiver: a}\ninhibit_rules: [{" + rule + "}]\n"
	}
	for _, tt := range []struct{ name, content, want string }{
		{"empty", "", "am.yml: route is required"},
		{"no route", "receivers: [{name: a}]", "route is required"},
		{"list", "[]", "configuration must be a mapping"},
		{"two documents", route("") + "---\nroute: {}", "single YAML document"},
		{"unknown field", route("foo: 1"), `am.yml:5:3: route: unknown field "foo"`},
		{"tracing", route("") + "tracing: {endpoint: x}", "tracing is not supported"},
		{"event recorder", route("") + "event_recorder: {x: y}", "event_recorder is not supported"},

		{"no receiver", "route: {}", "receiver is required in the first route"},
		{"unknown receiver", route("routes: [{receiver: b}]"), `am.yml:5:23: route.routes[0]: unknown receiver "b"`},
		{"unknown receiver, deep", route("routes: [{}, {routes: [{receiver: b}]}]"), `route.routes[1].routes[0]: unknown receiver "b"`},
		{"first route, matchers", route("matchers: [a=b]"), "matchers is not allowed in the first route"},
		{"first route, match", route("match: {a: b}"), "match is not allowed in the first route"},
		{"first route, continue", route("continue: true"), "continue is not allowed in the first route"},
		{"first route, muted", route("mute_time_intervals: [x]"), "mute_time_intervals is not allowed in the first route"},
		{"unknown interval", route("routes: [{active_time_intervals: [y]}]"), `unknown time interval "y"`},
		{"matcher", route("routes: [{matchers: [a]}]"), "am.yml:5:24: route.routes[0]: invalid matchers: bad matcher format: a"},
		{"matcher expression", route("routes: [{matchers: ['a=~\"[\"']}]"), "invalid matchers: error parsing regexp"},
		{"matchers not a list", route("routes: [{matchers: a=b}]"), "matchers must be a list"},
		{"match_re", route("routes: [{match_re: {a: '['}}]"), "invalid match_re: error parsing regexp"},
		{"match_re without value", route("routes: [{match_re: {a: }}]"), `match_re: the expression of "a" is missing`},
		{"group_by twice", route("group_by: [a, a]"), `label "a" is twice in group_by`},
		{"group_by all", route("group_by: [a, '...']"), "group_by cannot have both"},
		{"group_by empty", route("group_by: ['']"), `invalid label name ""`},
		{"group_wait", route("group_wait: -1s"), "group_wait must not be negative"},
		{"group_interval", route("group_interval: 0s"), "group_interval must be positive"},
		{"repeat_interval", route("repeat_interval: 0s"), "repeat_interval must be positive"},
		{"duration", route("repeat_interval: x"), `invalid "repeat_interval": invalid duration "x"`},
		{"route label", route("labels: {a: '{{ .B'}"), "invalid template in label a"},

		{"weekday", interval("weekdays: [mon]"), `time interval "x": invalid "weekdays": mon is not a valid weekday`},
		{"time", interval("times: [{start_time: '9:00', end_time: '10:00'}]"), `invalid "times"`},
		{"time field", interval("times: [{start_time: '09:00', end_time: '10:00', x: 1}]"), `unknown field "x" in times`},
		{"location", interval("location: Nowhere"), `invalid "location"`},
		{"interval twice", interval("") + "mute_time_intervals: [{name: x}]", `time interval "x": the name is used twice`},
		{"interval without name", route("") + "mute_time_intervals: [{}]", "mute_time_intervals[0]: name is required"},
		{"inhibit field", inhibit("name: n, x: y"), `inhibition rule "n": unknown field "x"`},
		{"inhibit matcher", inhibit("target_matchers: [a]"), "inhibit_rules[0]: invalid target_matchers"},
		{"inhibit equal", inhibit("equal: ['']"), "invalid label name"},

		{"receiver without name", route("") + "receivers2: 1", `unknown field "receivers2"`},
		{"receiver twice", "route: {receiver: a}\nreceivers: [{name: a}, {name: a}]", `receiver "a": the name is used twice`},
		{"receiver name", "route: {receiver: a}\nreceivers: [{name: a}, {}]", "receivers[1]: name is required"},
		{"receiver label", receiver("labels: {name: b}"), `the label "name" must be the name of the receiver`},
		{"unknown channel", receiver("foo_configs: []"), `unknown field "foo_configs"`},
		{"null channel", receiver("webhook_configs: [null]"), "webhook_configs must be a list of mappings"},

		{"global field", inReceiver("foo: 1", ""), `global: unknown field "foo"`},
		{"global secrets", inReceiver("telegram_bot_token: a, telegram_bot_token_file: b", ""), "telegram_bot_token_file cannot be used with telegram_bot_token"},
		{"global Slack", inReceiver("slack_app_token: a, slack_api_url: 'https://a'", ""), "slack_app_token cannot be used with slack_api_url"},
		{"global smarthost", inReceiver("smtp_smarthost: a", ""), "invalid smtp_smarthost, want host:port"},
		{"resolve_timeout", inReceiver("resolve_timeout: -1m", ""), "resolve_timeout must not be negative"},

		{"webhook without url", receiver("webhook_configs: [{}]"), `am.yml:5:23: receiver "a": webhook_configs[0]: url or url_file is required`},
		{"webhook both", hook("url_file: b"), "url_file cannot be used with url"},
		{"webhook timeout", hook("timeout: -1s"), "timeout must not be negative"},
		{"webhook max_alerts", hook("max_alerts: -1"), `invalid value for "max_alerts"`},
		{"webhook payload", hook("payload: {a: [b, '{{ foo }}']}"), `invalid template in payload: template: :1: function "foo" not defined`},
		{"http field", hook("http_config: {basic_auth: {foo: 1}}"), `am.yml:5:69: receiver "a": webhook_configs[0]: unknown field "foo" in basic_auth`},
		{"http header field", hook("http_config: {http_headers: {X-A: {value: 1}}}"), `unknown field "value" in X-A`},
		{"http auth", hook("http_config: {basic_auth: {username: a}, bearer_token: b}"), "at most one of basic_auth"},
		{"http secret manager", hook("http_config: {basic_auth: {username: a, password_ref: b}}"), "password_ref requires a secret manager"},
		{"http scalar", hook("http_config: 1"), "http_config must be a mapping"},
		{"discord", receiver("discord_configs: [{}]"), "webhook_url or webhook_url_file is required"},
		{"discord title", receiver("discord_configs: [{webhook_url: 'https://a', title: '{{ template \"x\" . }}'}]"), `title uses the template "x", which is not defined`},
		{"missing template in a branch", receiver("discord_configs: [{webhook_url: 'https://a', title: '{{ if .A }}{{ else }}{{ range .B }}{{ with .C }}{{ template \"x\" }}{{ end }}{{ end }}{{ end }}'}]"), `the template "x"`},
		{"teams summary", receiver("msteamsv2_configs: [{webhook_url: 'https://a', summary: b}]"), `unknown field "summary"`},
		{"email to", receiver("email_configs: [{from: a, smarthost: 'b:25'}]"), "to is required"},
		{"email from", receiver("email_configs: [{to: a, smarthost: 'b:25'}]"), "from is required"},
		{"email smarthost", receiver("email_configs: [{to: a, from: b}]"), "smarthost is required"},
		{"email headers", receiver("email_configs: [{to: a, from: b, smarthost: 'c:1', headers: {a: b, A: c}}]"), `header "A" is defined twice`},
		{"email header", receiver("email_configs: [{to: a, from: b, smarthost: 'c:1', headers: {a: '{{ x }}'}}]"), "invalid template in header a"},
		{"email tls", receiver("email_configs: [{to: a, from: b, smarthost: 'c:1', tls_config: {foo: 1}}]"), `unknown field "foo" in tls_config`},
		{"email threading", receiver("email_configs: [{to: a, from: b, smarthost: 'c:1', threading: {enabled: true}}]"), "thread_by_date must be none or daily"},
		{"email threading header", receiver("email_configs: [{to: a, from: b, smarthost: 'c:1', headers: {references: x}, threading: {enabled: true, thread_by_date: none}}]"), "the header References cannot be used with threading"},
		{"rocketchat", receiver("rocketchat_configs: [{token: a}]"), "token_id is required"},
		{"rocketchat token", receiver("rocketchat_configs: [{token_id: a}]"), "token is required"},
		{"slack address", receiver("slack_configs: [{channel: a}]"), "api_url or app_token is required"},
		{"slack both", receiver("slack_configs: [{api_url: 'https://a', app_token: b}]"), "app_token cannot be used with api_url"},
		{"slack authorization", receiver("slack_configs: [{app_token: b, http_config: {authorization: {credentials: c}}}]"), "app_token cannot be used with authorization"},
		{"slack update", receiver("slack_configs: [{api_url: 'https://a', update_message: true}]"), "update_message requires the token of an app"},
		{"slack field", receiver("slack_configs: [{api_url: 'https://a', fields: [{title: b}]}]"), "title and value are required in fields"},
		{"slack action", receiver("slack_configs: [{api_url: 'https://a', actions: [{type: a, text: b}]}]"), "url or name is required in actions"},
		{"slack action text", receiver("slack_configs: [{api_url: 'https://a', actions: [{url: b}]}]"), "type and text are required in actions"},
		{"slack confirm", receiver("slack_configs: [{api_url: 'https://a', actions: [{type: a, text: b, name: c, confirm: {}}]}]"), "text is required in confirm"},
		{"telegram token", receiver("telegram_configs: [{chat_id: 1}]"), "bot_token is required"},
		{"telegram chat", receiver("telegram_configs: [{bot_token: a}]"), "chat_id or chat_id_file is required"},
		{"telegram chats", receiver("telegram_configs: [{bot_token: a, chat_id: 1, chat_id_file: b}]"), "chat_id_file cannot be used with chat_id"},
		{"telegram mode", receiver("telegram_configs: [{bot_token: a, chat_id: 1, parse_mode: b}]"), "parse_mode must be"},
		{"incident.io", receiver("incidentio_configs: [{alert_source_token: a}]"), "url or url_file is required"},
		{"incident.io token", receiver("incidentio_configs: [{url: 'https://a'}]"), "alert_source_token is required"},
		{"incident.io tokens", receiver("incidentio_configs: [{url: 'https://a', alert_source_token: b, http_config: {bearer_token: c}}]"), "alert_source_token cannot be used with another authentication"},
		{"incident.io metadata", receiver("incidentio_configs: [{url: 'https://a', alert_source_token: b, metadata: {c: '{{ x }}'}}]"), "invalid template in metadata c"},
		{"jira", receiver("jira_configs: [{project: a, issue_type: b}]"), "api_url is required"},
		{"jira project", receiver("jira_configs: [{api_url: 'https://a', issue_type: b}]"), "project is required"},
		{"jira issue type", receiver("jira_configs: [{api_url: 'https://a', project: b}]"), "issue_type is required"},
		{"jira type", receiver("jira_configs: [{api_url: 'https://a', project: b, issue_type: c, api_type: d}]"), "api_type must be auto, cloud or datacenter"},
		{"jira summary", receiver("jira_configs: [{api_url: 'https://a', project: b, issue_type: c, summary: {text: d}}]"), `unknown field "text" in summary`},
		{"jira summary list", receiver("jira_configs: [{api_url: 'https://a', project: b, issue_type: c, summary: [d]}]"), `invalid value for "summary"`},
		{"jira description", receiver("jira_configs: [{api_url: 'https://a', project: b, issue_type: c, description: {template: '{{ x }}'}}]"), "invalid template in template"},
		{"jira label", receiver("jira_configs: [{api_url: 'https://a', project: b, issue_type: c, labels: ['{{ x }}']}]"), "invalid template in labels"},
		{"jira field", receiver("jira_configs: [{api_url: 'https://a', project: b, issue_type: c, fields: {a: ['{{ x }}']}}]"), "invalid template in fields"},
		{"jira duration", receiver("jira_configs: [{api_url: 'https://a', project: b, issue_type: c, reopen_duration: -1h}]"), "reopen_duration must not be negative"},
		{"mattermost", receiver("mattermost_configs: [{text: a}]"), "webhook_url is required"},
		{"mattermost both", receiver("mattermost_configs: [{webhook_url: 'https://a', webhook_url_file: b}]"), "webhook_url_file cannot be used with webhook_url"},
		{"mattermost field", receiver("mattermost_configs: [{webhook_url: 'https://a', attachments: [{fields: [{title: b}]}]}]"), "title and value are required in fields"},
		{"mattermost text", receiver("mattermost_configs: [{webhook_url: 'https://a', attachments: [{text: '{{ x }}'}]}]"), "invalid template in text"},
		{"mattermost priority", receiver("mattermost_configs: [{webhook_url: 'https://a', priority: {level: b}}]"), `unknown field "level" in priority`},
		{"opsgenie", receiver("opsgenie_configs: [{message: a}]"), "api_key is required"},
		{"opsgenie responder", receiver("opsgenie_configs: [{api_key: a, responders: [{type: team}]}]"), "id, name or username is required in responders"},
		{"opsgenie responder type", receiver("opsgenie_configs: [{api_key: a, responders: [{name: b, type: c}]}]"), "must be one of: team, teams"},
		{"pagerduty", receiver("pagerduty_configs: [{}]"), "routing_key or service_key is required"},
		{"pagerduty both", receiver("pagerduty_configs: [{routing_key: a, routing_key_file: b}]"), "routing_key_file cannot be used with routing_key"},
		{"pagerduty details", receiver("pagerduty_configs: [{routing_key: a, details: {b: {c: '{{ x }}'}}}]"), "invalid template in details"},
		{"pagerduty link", receiver("pagerduty_configs: [{routing_key: a, links: [{url: b}]}]"), `unknown field "url" in links`},
		{"pushover", receiver("pushover_configs: [{token: a}]"), "user_key or user_key_file is required"},
		{"pushover token", receiver("pushover_configs: [{user_key: a}]"), "token or token_file is required"},
		{"pushover format", receiver("pushover_configs: [{user_key: a, token: b, html: true, monospace: true}]"), "monospace cannot be used with html"},
		{"pushover retry", receiver("pushover_configs: [{user_key: a, token: b, retry: -1s}]"), "retry must not be negative"},
		{"sns", receiver("sns_configs: [{}]"), "one of topic_arn, phone_number and target_arn is required"},
		{"sns two targets", receiver("sns_configs: [{topic_arn: a, phone_number: b}]"), "one of topic_arn, phone_number and target_arn is required"},
		{"sns key", receiver("sns_configs: [{topic_arn: a, sigv4: {access_key: b}}]"), "access_key and secret_key must be used together"},
		{"sns role", receiver("sns_configs: [{topic_arn: a, sigv4: {tags: {b: c}}}]"), "tags can only be used with role_arn"},
		{"sns attribute", receiver("sns_configs: [{topic_arn: a, attributes: {b: '{{ x }}'}}]"), "invalid template in attributes"},
		{"victorops", receiver("victorops_configs: [{routing_key: a}]"), "api_key is required"},
		{"victorops routing key", receiver("victorops_configs: [{api_key: a}]"), "routing_key is required"},
		{"victorops field", receiver("victorops_configs: [{api_key: a, routing_key: b, custom_fields: {entity_id: c}}]"), "entity_id cannot be in custom_fields"},
		{"webex", receiver("webex_configs: [{http_config: {bearer_token: a}}]"), "room_id is required"},
		{"webex token", receiver("webex_configs: [{room_id: a}]"), "the token of the bot is required"},
		{"wechat", receiver("wechat_configs: [{corp_id: a}]"), "api_secret is required"},
		{"wechat corporation", receiver("wechat_configs: [{api_secret: a}]"), "corp_id is required"},
		{"wechat type", receiver("wechat_configs: [{api_secret: a, corp_id: b, message_type: html}]"), "message_type must be text or markdown"},
		{"global mattermost", inReceiver("mattermost_webhook_url: 'https://a', mattermost_webhook_url_file: b", ""), "mattermost_webhook_url_file cannot be used"},
		{"google chat", receiver("googlechat_configs: [{}]"), "webhook_url or webhook_url_file is required"},
		{"gotify url", receiver("gotify_configs: [{token: a}]"), "url is required"},
		{"gotify token", receiver("gotify_configs: [{url: 'https://a'}]"), "token is required"},
		{"gotify priority", receiver("gotify_configs: [{url: 'https://a', token: b, priority: high}]"), "priority must be a positive number"},
		{"matrix url", receiver("matrix_configs: [{access_token: a, room: '!b'}]"), "url is required, here or as matrix_url"},
		{"matrix token", receiver("matrix_configs: [{url: 'https://a', room: '!b'}]"), "access_token is required"},
		{"matrix room", receiver("matrix_configs: [{url: 'https://a', access_token: b}]"), "room is required"},
		{"matrix room name", receiver("matrix_configs: [{url: 'https://a', access_token: b, room: c}]"), "room must be an identifier that starts with !"},
		{"matrix type", receiver("matrix_configs: [{url: 'https://a', access_token: b, room: '!c', message_type: html}]"), "message_type must be text or notice"},
		{"matrix authentication", receiver("matrix_configs: [{url: 'https://a', access_token: b, room: '!c', http_config: {bearer_token: d}}]"), "access_token cannot be used with another authentication"},
		{"zulip bot", receiver("zulip_configs: [{url: 'https://a', api_key: b, channel: c}]"), "bot_email is required"},
		{"zulip key", receiver("zulip_configs: [{url: 'https://a', bot_email: b, channel: c}]"), "api_key is required"},
		{"zulip target", receiver("zulip_configs: [{url: 'https://a', bot_email: b, api_key: c, channel: d, to: e}]"), "one of channel and to is required"},
		{"signal number", receiver("signal_configs: [{url: 'https://a', to: b}]"), "number is required"},
		{"signal to", receiver("signal_configs: [{url: 'https://a', number: b}]"), "to is required"},
		{"nextcloud", receiver("nextcloudtalk_configs: [{url: 'https://a', username: b, conversation: c}]"), "username and password, or bot_secret, are required"},
		{"nextcloud bot", receiver("nextcloudtalk_configs: [{url: 'https://a', username: b, bot_secret: c, conversation: d}]"), "bot_secret cannot be used with username"},
		{"nextcloud conversation", receiver("nextcloudtalk_configs: [{url: 'https://a', bot_secret: c}]"), "conversation is required"},
		{"apprise", receiver("apprise_configs: [{url: 'https://a'}]"), "one of key and urls is required"},
		{"apprise both", receiver("apprise_configs: [{url: 'https://a', key: b, urls: c}]"), "one of key and urls is required"},
		{"apprise tag", receiver("apprise_configs: [{url: 'https://a', urls: b, tag: c}]"), "tag can only be used with key"},
		{"apprise type", receiver("apprise_configs: [{url: 'https://a', key: b, type: c}]"), "type must be one of: info"},
		{"apprise format", receiver("apprise_configs: [{url: 'https://a', key: b, format: c}]"), "format must be one of: text"},
		{"feishu", receiver("feishu_configs: [{}]"), "webhook_url or webhook_url_file is required"},
		{"feishu secret", receiver("feishu_configs: [{webhook_url: 'https://a', secret: b, secret_file: c}]"), "secret_file cannot be used with secret"},
		{"dingtalk", receiver("dingtalk_configs: [{}]"), "webhook_url or webhook_url_file is required"},
		{"line token", receiver("line_configs: [{to: a}]"), "access_token is required"},
		{"line to", receiver("line_configs: [{access_token: a}]"), "to is required"},
		{"sms", receiver("sms_configs: [{to: a}]"), "one of freemobile, ovh and twilio is required"},
		{"sms two", receiver("sms_configs: [{freemobile: {user: a, password: b}, twilio: {account_sid: a, auth_token: b, from: c}}]"), "one of freemobile, ovh and twilio is required"},
		{"sms to", receiver("sms_configs: [{twilio: {account_sid: a, auth_token: b, from: c}}]"), "to is required"},
		{"sms length", receiver("sms_configs: [{freemobile: {user: a, password: b}, max_length: 1601}]"), "max_length must be from 1 to 1600"},
		{"free mobile", receiver("sms_configs: [{freemobile: {user: a, password: b}, to: c}]"), "to cannot be used with freemobile"},
		{"free mobile password", receiver("sms_configs: [{freemobile: {user: a}}]"), "password or password_file is required"},
		{"ovh", receiver("sms_configs: [{ovh: {service_name: a, application_secret: b, consumer_key: c}, to: d}]"), "application_key is required"},
		{"ovh endpoint", receiver("sms_configs: [{ovh: {endpoint: ovh-us, service_name: a, application_key: a, application_secret: b, consumer_key: c}, to: d}]"), "endpoint must be ovh-eu or ovh-ca"},
		{"twilio from", receiver("sms_configs: [{twilio: {account_sid: a, auth_token: b}, to: d}]"), "one of from and messaging_service_sid is required"},
		{"ntfy topic", receiver("ntfy_configs: [{}]"), "topic is required"},
		{"ntfy priority", receiver("ntfy_configs: [{topic: a, priority: 6}]"), "priority must be one of: 1, 2"},
		{"ntfy tokens", receiver("ntfy_configs: [{topic: a, token: b, token_file: c}]"), "token_file cannot be used with token"},
		{"ntfy authentication", receiver("ntfy_configs: [{topic: a, token: b, http_config: {bearer_token: c}}]"), "token cannot be used with another authentication"},
		{"ntfy tags", receiver("ntfy_configs: [{topic: a, tags: '{{ template \"b\" }}'}]"), `tags uses the template "b"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, err := alertmanager.Parse("am.yml", []byte(tt.content))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v\nwant %s", err, tt.want)
			}
			if c != nil {
				t.Error("an invalid configuration is returned")
			}
		})
	}
}

func TestAlertmanagerErrorsHideSecrets(t *testing.T) {
	for _, content := range []string{
		inReceiver("http_config: {proxy_url: 'http://u:SECRET@[x'}", ""),
		inReceiver("slack_api_url: 'ftp://SECRET'", ""),
		inReceiver("slack_api_url: 'http://SECRET:x y'", ""),
		inReceiver("smtp_auth_password: [SECRET]", ""),
		inReceiver("http_config: {basic_auth: {username: a, password: [SECRET]}}", ""),
		inReceiver("", "webhook_configs: [{url: 'SECRET'}]"),
		inReceiver("", "webhook_configs: [{url: 'https://a/SECRET{{ SECRET'}]"),
		inReceiver("", "discord_configs: [{webhook_url: 'SECRET'}]"),
		inReceiver("", "telegram_configs: [{chat_id: SECRET}]"),
		inReceiver("mattermost_webhook_url: SECRET", ""),
		inReceiver("", "pagerduty_configs: [{routing_key: '{{ SECRET'}]"),
		inReceiver("", "opsgenie_configs: [{api_key: '{{ SECRET'}]"),
		inReceiver("", "pushover_configs: [{user_key: '{{ SECRET', token: '{{ SECRET'}]"),
		inReceiver("", "wechat_configs: [{api_secret: '{{ SECRET', corp_id: a}]"),
		inReceiver("", "sns_configs: [{topic_arn: a, sigv4: {access_key: b, secret_key: [SECRET]}}]"),
	} {
		if _, err := alertmanager.Parse("am.yml", []byte(content)); err == nil || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s: error = %v", content, err)
		}
	}
}

func TestAlertmanagerTemplateFiles(t *testing.T) {
	dir := t.TempDir()
	title := `{{ template "my.title" . }}`
	content := "templates: ['tpl/*.tmpl']\n" + inReceiver("", "discord_configs: [{webhook_url: 'https://a', title: '"+title+"'}]")
	file := writeRules(t, dir, "am.yml", content)
	load := func() (*alertmanager.Config, error) { return alertmanager.Load(file) }

	// Like Alertmanager, a pattern without any file is not an error by itself.
	if _, err := load(); err == nil || !strings.Contains(err.Error(), `"my.title", which is not defined`) {
		t.Errorf("no file: error = %v", err)
	}
	if err := os.Mkdir(filepath.Join(dir, "tpl"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeRules(t, filepath.Join(dir, "tpl"), "a.tmpl", `{{ define "my.title" }}{{ .Status | toUpper }}{{ template "__subject" . }}{{ end }}`)
	c, err := load()
	if err != nil || c.Receivers[0].Discord[0].Title != title || !reflect.DeepEqual(c.Templates, []string{filepath.Join(dir, "tpl/*.tmpl")}) {
		t.Errorf("configuration = %+v, %v", c, err)
	}
	writeRules(t, filepath.Join(dir, "tpl"), "b.tmpl", `{{ define "b" }}{{ template "gone" }}{{ end }}`)
	if _, err := load(); err == nil || !strings.Contains(err.Error(), `am.yml:1:12: template "b" uses the template "gone"`) {
		t.Errorf("missing template: error = %v", err)
	}
	writeRules(t, filepath.Join(dir, "tpl"), "b.tmpl", `{{ define "b" }}`)
	if _, err := load(); err == nil || !strings.Contains(err.Error(), "am.yml:1:13: invalid template file: template: b.tmpl:1") {
		t.Errorf("invalid file: error = %v", err)
	}
	if _, err := alertmanager.Parse("am.yml", []byte("templates: ['[']\n"+inReceiver("", ""))); err == nil || !strings.Contains(err.Error(), "invalid pattern") {
		t.Errorf("invalid pattern: error = %v", err)
	}
	if _, err := alertmanager.Load(filepath.Join(dir, "none.yml")); err == nil {
		t.Error("no error for a missing file")
	}
}

func TestAlertmanagerCLI(t *testing.T) {
	dir := t.TempDir()
	good := writeRules(t, dir, "good.yml", inReceiver("", "webhook_configs: [{url: 'https://a'}]"))
	bad := writeRules(t, dir, "bad.yml", inReceiver("", "webhook_configs: [{}]"))
	rule := writeRules(t, dir, "rules.yml", inRule("alert: A", "expr: up == 0"))
	for _, tt := range []struct {
		args           []string
		code           int
		stdout, stderr string
	}{
		{[]string{"check", "--alertmanager-config", good}, 0, good + ": valid, routes: 1, receivers: 1, inhibition rules: 0\n", ""},
		{[]string{"check", "--alertmanager-config", good, rule}, 0, "rules: 1\n", ""},
		{[]string{"check", "--alertmanager-config", bad, rule}, 1, "rules: 1\n", "url or url_file is required"},
	} {
		var stdout, stderr bytes.Buffer
		if code := cli.Run(context.Background(), tt.args, "", &stdout, &stderr); code != tt.code || !strings.Contains(stdout.String(), tt.stdout) || !strings.Contains(stderr.String(), tt.stderr) {
			t.Errorf("%v: exit code = %d\n%s\n%s", tt.args, code, stdout.String(), stderr.String())
		}
	}
	if code := cli.Run(context.Background(), []string{"check", "--alertmanager-config", good}, "", failingWriter{}, &bytes.Buffer{}); code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
}

func TestAlertmanagerChannelList(t *testing.T) {
	c := parseRouting(t, `
route: {receiver: a}
receivers:
  - name: a
    discord_configs: [{webhook_url: "http://a"}]
    email_configs: [{to: a@example.com, from: b@example.com, smarthost: "localhost:25"}]
    incidentio_configs: [{url: "http://a", alert_source_token: a}]
    jira_configs: [{api_url: "http://a", project: a, issue_type: a}]
    mattermost_configs: [{webhook_url: "http://a"}]
    opsgenie_configs: [{api_key: a}]
    pagerduty_configs: [{routing_key: a}]
    pushover_configs: [{user_key: a, token: a}]
    sns_configs: [{topic_arn: a}]
    victorops_configs: [{api_key: a, routing_key: a}]
    webex_configs: [{room_id: a, http_config: {bearer_token: a}}]
    wechat_configs: [{api_secret: a, corp_id: a}]
    msteams_configs: [{webhook_url: "http://a"}]
    msteamsv2_configs: [{webhook_url: "http://a"}]
    rocketchat_configs: [{channel: a, token_id: a, token: a}]
    slack_configs: [{api_url: "http://a"}, {api_url: "http://b", send_resolved: true}]
    telegram_configs: [{chat_id: 1, bot_token: a}]
    webhook_configs: [{url: "http://a", send_resolved: false}]
    googlechat_configs: [{webhook_url: "http://a"}]
    gotify_configs: [{url: "http://a", token: a}]
    ntfy_configs: [{topic: a}]
    apprise_configs: [{url: "http://a", key: a}]
    dingtalk_configs: [{webhook_url: "http://a"}]
    feishu_configs: [{webhook_url: "http://a"}]
    line_configs: [{access_token: a, to: a}]
    matrix_configs: [{url: "http://a", access_token: a, room: "!a"}]
    nextcloudtalk_configs: [{url: "http://a", bot_secret: a, conversation: a}]
    signal_configs: [{url: "http://a", number: a, to: a}]
    sms_configs: [{freemobile: {user: a, password: a}}]
    zulip_configs: [{url: "http://a", bot_email: a, api_key: a, channel: a, send_resolved: false}]`)
	var got []string
	for _, channel := range c.Receiver("a").Channels() {
		got = append(got, fmt.Sprintf("%s %T %v", channel, channel.Config, channel.SendResolved))
	}
	want := []string{
		"discord[0] alertmanager.Discord true", "email[0] alertmanager.Email false", "incidentio[0] alertmanager.Incidentio true",
		"jira[0] alertmanager.Jira true", "mattermost[0] alertmanager.Mattermost true", "msteams[0] alertmanager.MSTeams true",
		"msteamsv2[0] alertmanager.MSTeams true", "opsgenie[0] alertmanager.Opsgenie true", "pagerduty[0] alertmanager.PagerDuty true",
		"pushover[0] alertmanager.Pushover true", "rocketchat[0] alertmanager.RocketChat false", "slack[0] alertmanager.Slack false",
		"slack[1] alertmanager.Slack true", "sns[0] alertmanager.SNS true", "telegram[0] alertmanager.Telegram true",
		"victorops[0] alertmanager.VictorOps true", "webex[0] alertmanager.Webex true", "webhook[0] alertmanager.Webhook false",
		"wechat[0] alertmanager.WeChat false", "apprise[0] alertmanager.Apprise true", "dingtalk[0] alertmanager.DingTalk true",
		"feishu[0] alertmanager.Feishu true", "googlechat[0] alertmanager.GoogleChat true", "gotify[0] alertmanager.Gotify true",
		"line[0] alertmanager.Line true", "matrix[0] alertmanager.Matrix true", "nextcloudtalk[0] alertmanager.NextcloudTalk true",
		"ntfy[0] alertmanager.Ntfy true", "signal[0] alertmanager.Signal true", "sms[0] alertmanager.SMS true", "zulip[0] alertmanager.Zulip false",
	}
	if !slices.Equal(got, want) {
		t.Errorf("channels:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A global token is only for the server of the global address.
func TestAlertmanagerTokenServers(t *testing.T) {
	const global = "global: {gotify_url: 'https://a', gotify_token: secret, ntfy_url: 'https://a', ntfy_token: secret}\nroute: {receiver: r}\nreceivers: [{name: r, "
	r := parseAlertmanager(t, global+"gotify_configs: [{url: 'https://a/path'}], ntfy_configs: [{topic: t, url: 'https://a/path'}, {topic: t, url: 'http://a'}]}]").Receivers[0]
	if r.Gotify[0].Token != "secret" || r.Ntfy[0].HTTP.Authorization == nil {
		t.Errorf("receiver = %+v, want the global tokens", r)
	}
	if r.Ntfy[1].HTTP.Authorization != nil {
		t.Error("the global token of ntfy is sent without encryption")
	}
	for _, address := range []string{"https://b", "http://a"} {
		_, err := alertmanager.Parse("am.yml", []byte(global+"gotify_configs: [{url: '"+address+"'}]}]"))
		if err == nil || !strings.Contains(err.Error(), "for the same server") {
			t.Errorf("%s: error = %v", address, err)
		}
	}
}

func TestAlertmanagerOwnSettings(t *testing.T) {
	r := parseAlertmanager(t, `
global: {slack_app_token: secret, ntfy_token: secret, http_config: {basic_auth: {username: u, password: p}}}
route: {receiver: a}
receivers:
  - name: a
    slack_configs: [{api_url_file: /run/hook, channel: '#a', http_config: {}}]
    ntfy_configs: [{topic: a, token: own}, {topic: a}, {topic: a, http_config: {basic_auth: {username: v, password: p}}}, {topic: a, url: 'https://other'}]
`).Receivers[0]
	if s := r.Slack[0]; s.APIURL != nil || s.APIURLFile != "/run/hook" || s.AppToken != "" || s.HTTP.Authorization != nil {
		t.Errorf("Slack = %+v, want its own webhook", s)
	}
	for i, want := range []string{"own", "secret"} { // A token replaces the global authentication.
		if c := r.Ntfy[i].HTTP; c.BasicAuth != nil || c.Authorization == nil || string(c.Authorization.Credentials) != want {
			t.Errorf("ntfy %d = %+v, want the token %s", i, c, want)
		}
	}
	for i, want := range map[int]string{2: "v", 3: "u"} {
		if c := r.Ntfy[i].HTTP; c.Authorization != nil || c.BasicAuth == nil || c.BasicAuth.Username != want {
			t.Errorf("ntfy %d = %+v, want the user %s", i, c, want)
		}
	}
}
