package test

import (
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func hmacSHA256(key, text string) []byte {
	hash := hmac.New(sha256.New, []byte(key))
	hash.Write([]byte(text))
	return hash.Sum(nil)
}

// recent checks a time given as a number of seconds, or of milliseconds.
func recent(t *testing.T, text string, unit time.Duration) {
	t.Helper()
	n, err := strconv.ParseInt(text, 10, 64)
	if at := time.Unix(0, 0).Add(time.Duration(n) * unit); err != nil || time.Since(at).Abs() > time.Minute {
		t.Errorf("time = %s, %v", text, err)
	}
}

func TestMatrix(t *testing.T) {
	server := newChatServer(t, chatAnswer(500, ""), chatAnswer(200, `{"room_id": "!id:b"}`), chatAnswer(502, ""), chatAnswer(200, `{"event_id": "$1"}`), chatAnswer(200, `{"event_id": "$2"}`))
	n := newChatNotifier(t, "matrix_configs: [{url: '"+server.URL+"/x/', access_token: s, room: '#{{ .GroupLabels.team }}/a:b', text: '{{ .Status }}', html: '<b>{{ .CommonAnnotations.summary }}</b>', message_type: notice}]")
	if err := n.send(10 * time.Second); err != nil {
		t.Fatal(err)
	}
	all := server.all()
	if len(all) != 4 {
		t.Fatalf("requests = %v", server.steps())
	}
	for _, r := range all {
		if r.header.Get("Authorization") != "Bearer s" {
			t.Errorf("authorization = %q", r.header.Get("Authorization"))
		}
	}
	if all[1].method != http.MethodGet || all[1].uri != "/x/_matrix/client/v3/directory/room/%23db%2Fa:b" {
		t.Errorf("search = %s %s", all[1].method, all[1].uri)
	}
	// Another attempt has the same address, so that the server ignores it if it has the message.
	const send = "/x/_matrix/client/v3/rooms/%21id:b/send/m.room.message/"
	if all[2].method != http.MethodPut || !strings.HasPrefix(all[2].uri, send) || len(all[2].uri) < len(send)+20 || all[2].uri != all[3].uri {
		t.Errorf("messages = %s, %s", all[2].uri, all[3].uri)
	}
	want := map[string]any{"msgtype": "m.notice", "body": "firing", "format": "org.matrix.custom.html", "formatted_body": "<b>a &lt;b&gt; &amp; é</b>"}
	if !reflect.DeepEqual(all[3].body, want) {
		t.Errorf("body = %v", all[3].body)
	}
	// Another notification is another message.
	n = newChatNotifier(t, "matrix_configs: [{url: '"+server.URL+"/x', access_token: s, room: '!id:b', text: mine}]")
	if err := n.send(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	last := server.all()[4]
	if !strings.HasPrefix(last.uri, send) || last.uri == all[3].uri || last.body["format"] != nil || last.body["body"] != "mine" {
		t.Errorf("message = %s %v", last.uri, last.body)
	}
}

func TestMatrixDefaultHTML(t *testing.T) {
	server := newChatServer(t)
	n := newChatNotifier(t, "matrix_configs: [{url: '"+server.URL+"', access_token: s, room: '!a'}]")
	if err := n.send(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	const list = `<li><b>alertname</b>=NAME <b>team</b>=db <br>summary: a &lt;b&gt; &amp; é<br><a href="http://source">Source</a></li>`
	want := "<p><b>[FIRING:1] db </b></p><p>Firing:</p><ul>" + strings.Replace(list, "NAME", "A", 1) + "</ul><p>Resolved:</p><ul>" + strings.Replace(list, "NAME", "B", 1) + "</ul>"
	if got := server.all()[0].body["formatted_body"]; got != want {
		t.Errorf("HTML = %s\nwant   %s", got, want)
	}
}

// Each service checks the signature its own way.
func TestSignedMessages(t *testing.T) {
	send := func(settings string, answer func(w http.ResponseWriter)) chatRequest {
		t.Helper()
		server := newChatServer(t, answer)
		n := newChatNotifier(t, strings.NewReplacer("SERVER", server.URL, "PROXY", server.viaProxy(t)).Replace(settings))
		if err := n.send(5 * time.Second); err != nil {
			t.Fatalf("%s: %v", settings, err)
		}
		return server.all()[0]
	}

	r := send("feishu_configs: [{webhook_url: SERVER, secret: key}]", chatAnswer(200, `{"code": 0}`))
	at, _ := r.body["timestamp"].(string)
	recent(t, at, time.Second)
	if want := base64.StdEncoding.EncodeToString(hmacSHA256(at+"\nkey", "")); r.body["sign"] != want {
		t.Errorf("Feishu: signature = %v, want %s", r.body["sign"], want)
	}

	r = send("dingtalk_configs: [{webhook_url: 'SERVER/send?access_token=a', secret: key}]", chatAnswer(200, `{"errcode": 0}`))
	u, err := url.Parse(r.uri)
	if err != nil {
		t.Fatal(err)
	}
	query := u.Query()
	recent(t, query.Get("timestamp"), time.Millisecond)
	if want := base64.StdEncoding.EncodeToString(hmacSHA256("key", query.Get("timestamp")+"\nkey")); query.Get("sign") != want || query.Get("access_token") != "a" {
		t.Errorf("DingTalk: address = %s, want the signature %s", r.uri, want)
	}

	r = send("nextcloudtalk_configs: [{url: SERVER, bot_secret: key, conversation: a/b, message: '{{ .CommonAnnotations.summary }}'}]", chatAnswer(201, ""))
	random := r.header.Get("X-Nextcloud-Talk-Bot-Random")
	if want := hex.EncodeToString(hmacSHA256("key", random+"a <b> & é")); r.header.Get("X-Nextcloud-Talk-Bot-Signature") != want || len(random) < 32 {
		t.Errorf("Nextcloud: headers = %v, want the signature %s", r.header, want)
	}
	if r.uri != "/ocs/v2.php/apps/spreed/api/v1/bot/a%2Fb/message" || r.header.Get("Authorization") != "" || r.body["message"] != "a <b> & é" {
		t.Errorf("Nextcloud: %s %v", r.uri, r.body)
	}

	r = send("sms_configs: [{ovh: {endpoint: ovh-ca, service_name: sms-1, application_key: app, application_secret: key, consumer_key: consumer}, to: '+33 1,+332', message: 'é <', PROXY}]",
		chatAnswer(200, `{"validReceivers": ["+331", "+332"], "invalidReceivers": []}`))
	stamp := r.header.Get("X-Ovh-Timestamp")
	recent(t, stamp, time.Second)
	hash := sha1.Sum([]byte("key+consumer+POST+https://ca.api.ovh.com/1.0/sms/sms-1/jobs+" + r.raw + "+" + stamp))
	if want := "$1$" + hex.EncodeToString(hash[:]); r.header.Get("X-Ovh-Signature") != want || r.header.Get("X-Ovh-Application") != "app" || r.header.Get("X-Ovh-Consumer") != "consumer" {
		t.Errorf("OVHcloud: headers = %v, want the signature %s", r.header, want)
	}
	want := map[string]any{
		"message": "é <", "receivers": []any{"+331", "+332"}, "senderForResponse": true, "noStopClause": true, "priority": "high", "charset": "UTF-8",
	}
	if r.uri != "/1.0/sms/sms-1/jobs" || !reflect.DeepEqual(r.body, want) {
		t.Errorf("OVHcloud: %s %v", r.uri, r.body)
	}
	r = send("sms_configs: [{ovh: {service_name: a, application_key: b, application_secret: c, consumer_key: d, sender: Alerts}, to: '+1', PROXY}]", chatAnswer(200, ""))
	if r.body["sender"] != "Alerts" || r.body["senderForResponse"] != nil {
		t.Errorf("OVHcloud: %v", r.body)
	}
}

// A recipient that has the message does not receive it again because of another one.
func TestSeveralRecipients(t *testing.T) {
	const settings = "sms_configs: [{twilio: {account_sid: a, auth_token: secret, from: b}, to: '+1,+2,+3', message: '{{ .Status }}', PROXY}]"
	send := func(settings string, answers ...func(w http.ResponseWriter)) ([]string, *chatNotifier, error) {
		server := newChatServer(t, answers...)
		n := newChatNotifier(t, strings.NewReplacer("SERVER", server.URL, "PROXY", server.viaProxy(t)).Replace(settings))
		err := n.send(5 * time.Second)
		var to []string
		for _, r := range server.all() {
			if one, ok := r.body["To"].(string); ok {
				to = append(to, one)
			} else {
				line, _ := r.body["to"].(string)
				to = append(to, line+" "+r.header.Get("X-Line-Retry-Key"))
			}
		}
		return to, n, err
	}
	ok := chatAnswer(201, "{}")
	to, n, err := send(settings, ok, chatAnswer(500, ""), chatAnswer(400, `{"message": "not a number"}`), ok)
	if err != nil || !reflect.DeepEqual(to, []string{"+1", "+2", "+3", "+2"}) || !strings.Contains(n.logs.String(), "a recipient is refused") {
		t.Errorf("recipients = %v, error = %v\n%s", to, err, n.logs)
	}
	to, _, err = send(settings, chatAnswer(400, `{"message": "not a number"}`))
	if err == nil || !strings.Contains(err.Error(), "not a number") || len(to) != 3 {
		t.Errorf("recipients = %v, error = %v", to, err)
	}
	// The others do not receive the message again because of one that never works.
	to, n, err = send(settings, ok, chatAnswer(500, ""), ok, chatAnswer(500, ""))
	if err != nil || len(to) < 4 || slices.Contains(to[3:], "+1") || !strings.Contains(n.logs.String(), "some recipients did not receive") {
		t.Errorf("recipients = %v, error = %v\n%s", to, err, n.logs)
	}
	if s := n.set.Status()[0]; s.Sent != 1 || s.Failed != 0 {
		t.Errorf("status = %+v", s)
	}
	if _, _, err = send(settings, chatAnswer(500, "")); err == nil {
		t.Error("no error although nobody received the message")
	}
	// The key of LINE is the same for each attempt, and different for each recipient.
	to, _, err = send("line_configs: [{access_token: a, to: 'U1,C2', PROXY}]", chatAnswer(500, ""), ok, ok)
	if err != nil || len(to) != 3 || to[0] != to[2] || to[0][3:] == to[1][3:] || len(to[0]) != 3+36 {
		t.Errorf("requests = %v, error = %v", to, err)
	}
	// Some numbers may be refused by OVHcloud.
	_, n, err = send("sms_configs: [{ovh: {service_name: a, application_key: b, application_secret: secret, consumer_key: secret}, to: '+1,+2', PROXY}]",
		func(w http.ResponseWriter) {
			_ = json.NewEncoder(w).Encode(map[string]any{"validReceivers": []string{"+1"}, "invalidReceivers": []string{"+2"}})
		})
	if err != nil || !strings.Contains(n.logs.String(), "invalid=1") || strings.Contains(n.logs.String(), "secret") {
		t.Errorf("error = %v\n%s", err, n.logs)
	}
}
