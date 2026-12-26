package test

import (
	"strings"
	"testing"
	"time"

	"github.com/prometheus/alertmanager/alert"
	"github.com/prometheus/common/model"

	"github.com/bealerted/bealerted/internal/alertmanager"
)

func TestRunbookAddress(t *testing.T) {
	for _, tt := range []struct{ usual, other, want string }{
		{"https://wiki/a?b=c&d=e#f", "", "https://wiki/a?b=c&d=e#f"},
		{" HTTP://wiki/a\n", "", "HTTP://wiki/a"},
		{"", "https://wiki/b", "https://wiki/b"},
		{"see the wiki", "https://wiki/b", "https://wiki/b"},
		{"https://wiki/a", "https://wiki/b", "https://wiki/a"},
		{"javascript:alert(1)", "", ""},
		{"ftp://wiki/a", "", ""},
		{"https://", "", ""},
		{"/a", "", ""},
		{"https://wiki/a|<!channel>", "", ""},
		{"https://wiki/a and more", "", ""},
		{"", "", ""},
	} {
		if got := alertmanager.Runbook(map[string]string{"runbook_url": tt.usual, "runbook": tt.other}); got != tt.want {
			t.Errorf("%q, %q: got %q, want %q", tt.usual, tt.other, got, tt.want)
		}
	}
}

// withRunbooks gives a runbook to the two alerts of a notification: the first one fires.
func (n *chatNotifier) withRunbooks(firing, resolved string) {
	list := n.notification.Alerts
	for i, address := range []string{firing, resolved} {
		a := *list[i]
		a.Annotations = model.LabelSet{"summary": "s", "runbook_url": model.LabelValue(address)}
		list[i] = &a
	}
}

func TestRunbookMessages(t *testing.T) {
	const address = "https://wiki/disk?a=1&b=2"
	s := newChatServer(t, chatAnswer(200, `{"ok": true, "success": true, "errcode": 0, "code": 0, "status": 0, "result": "success", "event_id": "e"}`, "Content-Type", "application/json"))
	proxy := s.viaProxy(t)
	const line = "Runbook: " + address + "\n"
	for name, tt := range map[string]struct {
		settings string
		path     []any
		want     string
	}{
		"slack":         {"slack_configs: [{api_url: SERVER/, channel: c}]", []any{"attachments", 0, "text"}, line},
		"rocketchat":    {"rocketchat_configs: [{api_url: SERVER/, token: t, token_id: i}]", []any{"attachments", 0, "text"}, line},
		"discord":       {"discord_configs: [{webhook_url: SERVER/}]", []any{"embeds", 0, "description"}, line},
		"mattermost":    {"mattermost_configs: [{webhook_url: SERVER/}]", []any{"attachments", 0, "text"}, line},
		"msteams":       {"msteams_configs: [{webhook_url: SERVER/}]", []any{"text"}, line},
		"opsgenie":      {"opsgenie_configs: [{api_url: SERVER/, api_key: k}]", []any{"description"}, line},
		"victorops":     {"victorops_configs: [{api_url: SERVER/, api_key: k, routing_key: r}]", []any{"state_message"}, line},
		"pushover":      {"pushover_configs: [{user_key: u, token: t, PROXY}]", []any{"message"}, line},
		"telegram":      {"telegram_configs: [{api_url: SERVER, bot_token: t, chat_id: 1}]", []any{"text"}, strings.ReplaceAll(line, "&", "&amp;")},
		"webex":         {"webex_configs: [{api_url: SERVER/, room_id: r, http_config: {authorization: {credentials: x}}}]", []any{"markdown"}, line},
		"pagerduty":     {"pagerduty_configs: [{url: SERVER/, routing_key: k}]", []any{"links", 0, "href"}, address},
		"googlechat":    {"googlechat_configs: [{webhook_url: SERVER/}]", []any{"text"}, line},
		"gotify":        {"gotify_configs: [{url: SERVER/, token: t}]", []any{"message"}, line},
		"ntfy":          {"ntfy_configs: [{url: SERVER, topic: x}]", []any{"message"}, line},
		"zulip":         {"zulip_configs: [{url: SERVER/, bot_email: b@x.y, api_key: k, channel: c}]", []any{"content"}, line},
		"nextcloudtalk": {"nextcloudtalk_configs: [{url: SERVER/, username: u, password: p, conversation: c}]", []any{"message"}, line},
	} {
		t.Run(name, func(t *testing.T) {
			settings := strings.NewReplacer("SERVER", s.URL, "PROXY", proxy).Replace(tt.settings)
			text := func(firing, resolved string) string {
				t.Helper()
				n := newChatNotifier(t, settings)
				n.withRunbooks(firing, resolved)
				before := len(s.all())
				if err := n.send(5 * time.Second); err != nil {
					t.Fatal(err)
				}
				var got any = s.all()[before].body
				for _, step := range tt.path {
					switch step := step.(type) {
					case string:
						got, _ = got.(map[string]any)[step]
					case int:
						list, _ := got.([]any)
						if len(list) <= step {
							return ""
						}
						got = list[step]
					}
				}
				found, _ := got.(string)
				return found
			}
			// The runbook of what is over is not useful.
			if got := text(address, "https://wiki/over"); !strings.Contains(got, tt.want) || strings.Contains(got, "Runbook: https://wiki/over") {
				t.Errorf("got %q, want %q", got, tt.want)
			}
			if got := text("javascript:alert(1)", ""); strings.Contains(got, "Runbook") {
				t.Errorf("not a link: %q", got)
			}
		})
	}
}

func TestRunbookSeveral(t *testing.T) {
	s := newChatServer(t, chatAnswer(200, "ok"))
	n := newChatNotifier(t, "slack_configs: [{api_url: '"+s.URL+"', channel: c}]")
	var list []*alert.Alert
	for _, name := range strings.Fields("b a b c d e f g") {
		a := *n.notification.Alerts[0]
		a.Annotations = model.LabelSet{"runbook": model.LabelValue("https://wiki/" + name)}
		list = append(list, &a)
	}
	n.notification.Alerts = list
	if err := n.send(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	want := `"text":"Runbook: https://wiki/b\nRunbook: https://wiki/a\nRunbook: https://wiki/c\nRunbook: https://wiki/d\nRunbook: https://wiki/e\n"`
	if raw := s.all()[0].raw; !strings.Contains(raw, want) {
		t.Errorf("got %s", raw)
	}
}

// What a user writes does not change, in the settings or in a file of templates.
func TestRunbookOwnTexts(t *testing.T) {
	dir := t.TempDir()
	file := writeRules(t, dir, "own.tmpl", `{{ define "slack.default.text" }}mine{{ end }}{{ define "email.default.html" }}mine{{ end }}{{ define "ntfy.default.message" }}mine{{ end }}`)
	c, err := alertmanager.Parse(dir+"/am.yml", []byte(`
templates: ['`+file+`']
route: {receiver: ops}
receivers:
  - name: ops
    slack_configs: [{api_url: 'http://a', channel: c}, {api_url: 'http://a', channel: c, text: '{{ .Status }}'}]
    email_configs: [{to: a@b.c, from: a@b.c, smarthost: 'm:25'}]
    telegram_configs: [{bot_token: t, chat_id: 1}]
    pagerduty_configs: [{routing_key: k, links: []}, {routing_key: k, links: [{href: 'https://me', text: t}]}]
`))
	if err != nil {
		t.Fatal(err)
	}
	r := c.Receivers[0]
	for _, tt := range []struct{ got, want string }{
		{r.Slack[0].Text, `{{ template "slack.default.text" . }}`},
		{r.Slack[1].Text, `{{ .Status }}`},
		{r.Email[0].HTML, `{{ template "email.default.html" . }}`},
		// This one is not replaced.
		{r.Telegram[0].Message, `{{ template "__runbook" . }}{{ template "telegram.default.message" . }}`},
	} {
		if tt.got != tt.want {
			t.Errorf("got %q, want %q", tt.got, tt.want)
		}
	}
	if len(r.PagerDuty[0].Links) != 0 || len(r.PagerDuty[1].Links) != 1 {
		t.Errorf("links: %+v", r.PagerDuty)
	}
}

func TestRunbookEmail(t *testing.T) {
	c := parseRouting(t, "route: {receiver: ops}\nreceivers: [{name: ops, email_configs: [{to: a@b.c, from: a@b.c, smarthost: 'm:25'}]}]")
	render := func(address string) string {
		t.Helper()
		a := alert.New(model.Alert{Labels: model.LabelSet{"alertname": "A"}, Annotations: model.LabelSet{"runbook_url": model.LabelValue(address)}, StartsAt: time.Now()}, time.Now(), false)
		text, err := c.Template.ExecuteHTMLString(c.Receivers[0].Email[0].HTML, c.Template.Data("ops", nil, nil, "", a))
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	if text := render("https://wiki/a?b=1&c=2"); strings.Count(text, `<a href="https://wiki/a?b=1&amp;c=2"`) != 1 || !strings.Contains(text, ">Runbook</a>") || !strings.HasPrefix(strings.TrimSpace(text), "<!DOCTYPE") {
		t.Errorf("no button in %s", text)
	}
	if text := render("javascript:alert(1)"); strings.Contains(text, ">Runbook</a>") || strings.Contains(text, `href="javascript`) {
		t.Errorf("a button in %s", text)
	}
}
