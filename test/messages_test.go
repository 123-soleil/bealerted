package test

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bealerted/bealerted/internal/service"
)

func (r *running) message(body string) (int, string) {
	r.t.Helper()
	request, err := http.NewRequest(http.MethodPost, r.url+"/api/bealerted/v1/messages", strings.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	return r.do(request)
}

func TestMessages(t *testing.T) {
	server, refused := newChatServer(t), newChatServer(t, chatAnswer(403, "no"))
	r := &running{t: t, dir: t.TempDir(), logs: &safeBuffer{}}
	r.write("am.yml", `route: {receiver: ops}
receivers:
  - name: ops
    webhook_configs: [{url: "`+server.URL+`/s3cret"}, {url: "`+refused.URL+`/s3cret", send_resolved: false}]
    pagerduty_configs: [{routing_key: a, url: "`+server.URL+`"}]
  - name: calls
    pagerduty_configs: [{routing_key: a, url: "`+server.URL+`"}]
  - name: nobody
`)
	startStored(t, r)
	if _, body := r.request("GET", "/api/bealerted/v1/receivers"); strings.TrimSpace(body) != `[{"name":"ops","channels":["webhook[0]","webhook[1]"]},{"name":"calls","channels":[]},{"name":"nobody","channels":[]}]` {
		t.Errorf("receivers = %s", body)
	}
	for _, tt := range []struct {
		body string
		code int
		want string
	}{
		{`{"receiver":"ops","title":" Slow\npayments ","text":"We work on {{ it }}\n<b>","url":"https://example.com/","details":{"incident":"12"}}`, 200,
			`[{"channel":"webhook[0]","sent":true,"error":""},{"channel":"webhook[1]","sent":false,"error":"HTTP status 403`},
		{`{"receiver":"ops","channels":["webhook[0]"],"title":"a","text":"b"}`, 200, `[{"channel":"webhook[0]","sent":true,"error":""}]`},
		{`{"receiver":"ops","channels":["webhook[0]","pagerduty[0]"],"title":"a","text":"b"}`, 400, `has no channel \"pagerduty[0]\" for a message, it has: webhook[0], webhook[1]`},
		{`{"receiver":"x","title":"a","text":"b"}`, 400, `unknown receiver \"x\"`},
		{`{"receiver":"calls","title":"a","text":"b"}`, 400, "has no channel for a message"},
		{`{"receiver":"nobody","title":"a","text":"b"}`, 400, "has no channel for a message"},
		{`{"receiver":"ops","title":" ","text":"b"}`, 400, "needs a title and a text"},
		{`{"receiver":"ops","title":"a","text":"\n"}`, 400, "needs a title and a text"},
		{`{"receiver":"ops","title":"a","text":"b","url":"javascript:alert(1)"}`, 400, "invalid url"},
		{`{`, 400, "invalid message"},
		{`{"text":"` + strings.Repeat("x", 1<<20) + `"}`, 400, "too large"},
	} {
		if code, body := r.message(tt.body); code != tt.code || !strings.Contains(body, tt.want) || strings.Contains(body, "s3cret") {
			t.Errorf("%.90s: %d %s, want %d %s", tt.body, code, body, tt.code, tt.want)
		}
	}
	if all := server.all(); len(all) != 2 || strings.TrimSpace(all[0].raw) != `{"version":"1","type":"message","title":"Slow payments","text":"We work on {{ it }}\n\u003cb\u003e","url":"https://example.com/","details":{"incident":"12"}}` {
		t.Errorf("%d requests: %s", len(all), all[0].raw)
	}
	if n := len(refused.all()); n != 1 {
		t.Errorf("a refusal is tried %d times", n)
	}
	// A message is not an alert, nor a notification of the metrics.
	if _, body := r.request("GET", "/api/v2/alerts"); strings.TrimSpace(body) != "[]" {
		t.Errorf("alerts = %s", body)
	}
	if !r.metric(`bealerted_receiver_notifications_total{channel="webhook[0]",receiver="ops"} 0`) {
		t.Error("the messages are counted")
	}
	if logs := r.logs.String(); !strings.Contains(logs, "message sent") || !strings.Contains(logs, "message not sent") || strings.Contains(logs, "s3cret") {
		t.Errorf("logs = %s", logs)
	}

	// Another site cannot send a message, and a bealerted that only logs refuses it.
	request, err := http.NewRequest(http.MethodPost, r.url+"/api/bealerted/v1/messages", strings.NewReader(`{"receiver":"ops","title":"a","text":"b"}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Sec-Fetch-Site", "cross-site")
	if code, _ := r.do(request); code != http.StatusForbidden {
		t.Errorf("from another site: %d", code)
	}
	if code, body := startReceiver(t).message(`{"receiver":"team","title":"a","text":"b"}`); code != 409 {
		t.Errorf("only logged: %d %s", code, body)
	}
	m := newMetrics(t, nil)
	rules := startService(t, source(m.URL), map[string]string{"r.yml": ruleGroup("g", "alert: A, expr: up")})
	if code, body := rules.message(`{}`); code != 409 {
		t.Errorf("only rules: %d %s", code, body)
	}
	if _, body := rules.request("GET", "/api/bealerted/v1/receivers"); strings.TrimSpace(body) != "[]" {
		t.Errorf("only rules: %s", body)
	}
}

// Some people have an e-mail and others do not: it is sent, with the reason.
func TestMessagePartial(t *testing.T) {
	server := newChatServer(t, chatAnswer(200, "{}"), chatAnswer(400, `{"message": "no such number"}`))
	r := &running{t: t, dir: t.TempDir(), logs: &safeBuffer{}}
	r.write("am.yml", "route: {receiver: ops}\nreceivers: [{name: ops, sms_configs: [{twilio: {account_sid: a, auth_token: b, from: c}, to: '+1, +2', "+server.viaProxy(t)+"}]}]\n")
	startStored(t, r, func(o *service.Options) { o.Alertmanager = filepath.Join(r.dir, "am.yml") })
	code, body := r.message(`{"receiver":"ops","title":"a","text":"b"}`)
	if code != 200 || !strings.Contains(body, `"sent":true,"error":"`) || !strings.Contains(body, "no such number") || len(server.all()) != 2 {
		t.Errorf("%d: %s, %d requests", code, body, len(server.all()))
	}
}
