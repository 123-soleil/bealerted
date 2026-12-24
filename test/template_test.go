package test

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bealerted/bealerted/internal/config"
	"github.com/bealerted/bealerted/internal/datasource"
	"github.com/bealerted/bealerted/internal/evaluation"
	"github.com/bealerted/bealerted/internal/rules"
	"github.com/bealerted/bealerted/internal/template"
)

var templateEnv = template.Env{
	Now: time.Unix(1700000000, 0),
	External: template.External{
		URL: "https://alerts.example.com/path", Path: "/path", Labels: labels{"region": "eu"},
	},
	Query: func(_ context.Context, expr string) ([]datasource.Sample, error) {
		switch expr {
		case "none":
			return nil, nil
		case "fail":
			return nil, errors.New("connection refused")
		}
		return []datasource.Sample{
			sample(2, labels{"host": "b", "__name__": "up"}), sample(1, labels{"host": "a", "__value__": "v"}),
		}, nil
	},
}

func annotation(text string, value float64) (string, error) {
	parsed, err := (*template.Set)(nil).ParseAnnotation(text)
	if err != nil {
		return "", err
	}
	return parsed.ExpandAnnotation(context.Background(), templateEnv, template.AnnotationData{
		Labels: labels{"host": "db1.example.com:9100", "text": "a \"b\"\n<c>"}, Value: value, Expr: "x > 1",
		Type: "prometheus", ActiveAt: time.Unix(1699999000, 0).UTC(), For: 5 * time.Minute, IsPartial: true,
	})
}

func TestTemplateExpand(t *testing.T) {
	tests := []struct {
		text  string
		value float64
		want  string
	}{
		{"plain }} text", 0, "plain }} text"},
		{"", 0, ""},
		// Variables, and the same data as fields.
		{"{{ $labels.host }} is at {{ $value }}", 1.5, "db1.example.com:9100 is at 1.5"},
		{"{{ .Labels.host }} {{ .Value }} {{ .Expr }}", 2, "db1.example.com:9100 2 x > 1"},
		{"[{{ $labels.missing }}]", 0, "[]"},
		{"{{ $externalLabels.region }} {{ $externalURL }} {{ .ExternalLabels.region }}", 0, "eu https://alerts.example.com/path eu"},
		{"{{ $expr }} {{ $type }} {{ $for }} {{ $isPartial }}", 0, "x > 1 prometheus 5m0s true"},
		{"{{ (now | toTime).Sub $activeAt }}", 0, "16m40s"},
		{`{{ printf "%.2f" $value }}`, 1.234, "1.23"},
		{"{{ if gt $value 1.0 }}high{{ else }}low{{ end }}", 2, "high"},
		{`{{ define "t" }}<{{ .arg0 }}{{ .arg1 }}>{{ end }}{{ template "t" args "a" 1 }}`, 0, "<a1>"},
		// Queries
		{`{{ query "up" | first | value }}`, 0, "2"},
		{`{{ query "up" | sortByLabel "host" | first | label "host" }}`, 0, "a"},
		{`{{ $r := query "up" }}{{ $sorted := sortByLabel "host" $r }}{{ $r | first | label "host" }}`, 0, "b"},
		{`{{ range query "up" }}{{ .Labels.host }}={{ .Value }} {{ strvalue . }};{{ end }}`, 0, "b=2 up;a=1 v;"},
		{`{{ with query "none" }}some{{ else }}nothing{{ end }}`, 0, "nothing"},
		// Numbers
		{"{{ humanize $value }}", 0, "0"},
		{"{{ humanize $value }}", 1234567, "1.235M"},
		{"{{ humanize $value }}", -1500, "-1.5k"},
		{"{{ humanize $value }}", 0.00012, "120u"},
		{"{{ humanize $value }}", math.Inf(1), "+Inf"},
		{"{{ humanize $value }}", math.NaN(), "NaN"},
		{"{{ humanize1024 $value }}", 1048576, "1Mi"},
		{"{{ humanize1024 $value }}", 0.5, "0.5"},
		{"{{ humanizePercentage $value }}", 0.1234, "12.34%"},
		{`{{ "2000" | humanize }}`, 0, "2k"},
		// Times and durations
		{"{{ now }}", 0, "1.7e+09"},
		{"{{ humanizeDuration $value }}", 93784, "1d 2h 3m 4s"},
		{"{{ humanizeTimestamp $value }}", 1700000000, "2023-11-14 22:13:20 +0000 UTC"},
		{`{{ now | formatTime "2006-01-02" }}`, 0, "2023-11-14"},
		{"{{ toDuration $value }}", 90, "1m30s"},
		{`{{ parseDuration "1h30m" }} {{ parseDurationTime "1h30m" }}`, 0, "5400 1h30m0s"},
		// Text
		{`{{ title "aBc def" }} {{ toUpper "a" }} {{ toLower "B" }}`, 0, "ABc Def A b"},
		{`{{ match "a.c" "xabcx" }} {{ reReplaceAll "(a)b" "$1-" "abab" }}`, 0, "true a-a-"},
		{`{{ stripPort $labels.host }} {{ stripPort "host" }}`, 0, "db1.example.com host"},
		{`{{ stripDomain $labels.host }} {{ stripDomain "a.b" }} {{ stripDomain "10.0.0.1:80" }} {{ stripDomain "10.0.0.1" }}`, 0, "db1:9100 a 10.0.0.1:80 10.0.0.1"},
		// Escaping
		{"{{ $labels.text | jsonEscape }}", 0, `"a \"b\"\n\u003cc\u003e"`},
		{"{{ $labels.text | quotesEscape }}", 0, `a \"b\"\n\u003cc\u003e`},
		{"{{ $labels.text | crlfEscape }}", 0, `a "b"\n<c>`},
		{"{{ $labels.text | htmlEscape }}", 0, "a &#34;b&#34;\n&lt;c&gt;"},
		{`{{ safeHtml "<b>" }}`, 0, "<b>"},
		{`{{ pathEscape "a/b c" }} {{ queryEscape "a/b c" }} {{ urlQueryEscape "a b" }}`, 0, "a%2Fb%20c a%2Fb+c a+b"},
		// Links
		{`{{ externalURL }}{{ pathPrefix }}`, 0, "https://alerts.example.com/path/path"},
		{`{{ graphLink "a b" }} {{ tableLink "a" }}`, 0, "/graph?g0.expr=a+b&g0.tab=0 /graph?g0.expr=a&g0.tab=1"},
	}
	for _, tt := range tests {
		if got, err := annotation(tt.text, tt.value); err != nil || got != tt.want {
			t.Errorf("%s with %v = %q, %v, want %q", tt.text, tt.value, got, err, tt.want)
		}
	}
}

func TestTemplateExpandErrors(t *testing.T) {
	for text, want := range map[string]string{
		`{{ .Lables.host }}`:               "can't evaluate field Lables",
		`{{ query "none" | first }}`:       "the query has no result",
		`{{ query "fail" }}`:               "connection refused",
		`{{ humanize "x" }}`:               "invalid syntax",
		`{{ humanize1024 "x" }}`:           "invalid syntax",
		`{{ humanizePercentage "x" }}`:     "invalid syntax",
		`{{ toDuration "x" }}`:             "invalid syntax",
		`{{ toDuration "NaN" }}`:           "cannot be converted",
		`{{ toTime "x" }}`:                 "invalid syntax",
		`{{ formatTime "2006" "NaN" }}`:    "NaN",
		`{{ parseDuration "soon" }}`:       "invalid duration",
		`{{ reReplaceAll "(" "" "text" }}`: "missing closing )",
	} {
		_, err := annotation(text, 0)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error = %v, want %q", text, err, want)
			continue
		}
		if strings.Contains(err.Error(), "template: text") {
			t.Errorf("%s: error with a wrong position: %v", text, err)
		}
		var queryError *template.QueryError
		if got, want := errors.As(err, &queryError), strings.Contains(text, "fail"); got != want {
			t.Errorf("%s: query error = %v, want %v", text, got, want)
		}
	}
}

func TestTemplateCheck(t *testing.T) {
	tests := []struct {
		name string
		rule []string
		want string // Empty if the rule is valid.
	}{
		{"valid", []string{"alert: A", "expr: up", "labels: {a: '{{ $labels.b }}'}", "annotations: {c: '{{ $activeAt }}'}"}, ""},
		{"unclosed", []string{"alert: A", "expr: up", "annotations:", "  ok: fine", "  summary: '{{ $value'"}, `f.yml:8:20: group "g": rule "A": invalid template in annotation "summary": unclosed action`},
		{"unknown function", []string{"alert: A", "expr: up", "labels: {a: '{{ foo }}'}"}, `invalid template in label "a": function "foo" not defined`},
		{"unknown variable", []string{"alert: A", "expr: up", "annotations: {a: '{{ $label.b }}'}"}, `undefined variable "$label"`},
		{"unstable label", []string{"alert: A", "expr: up", "labels: {a: '{{ $activeAt }}'}"}, `undefined variable "$activeAt"`},
		{"template file", []string{"alert: A", "expr: up", `annotations: {a: '{{ if true }}{{ else }}{{ range $labels }}{{ with . }}{{ template "x" }}{{ end }}{{ end }}{{ end }}'}`}, `template "x" is not defined`},
		{"recording rule", []string{"record: a", "expr: up", "labels: {a: '{{ foo }}'}"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := rules.Parse("f.yml", []byte(inRule(tt.rule...)), nil, nil)
			if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Errorf("error = %v, want %q", err, tt.want)
			}
		})
	}
	for kind, wantError := range map[string]bool{"alert": true, "record": false} {
		data := "groups:\n  - name: g\n    labels: {a: '{{ foo }}'}\n    rules: [{" + kind + ": a, expr: up}]\n"
		if _, err := rules.Parse("f.yml", []byte(data), nil, nil); (err != nil) != wantError {
			t.Errorf("label of a group with %s: error = %v", kind, err)
		}
	}
	for _, rule := range []rules.Rule{{Alert: "A", Labels: labels{"a": "{{"}}, {Alert: "A", Annotations: labels{"a": "{{"}}} {
		if _, err := evaluation.NewGroup("f", rules.Group{Name: "g", Rules: []rules.Rule{rule}}, evaluation.Options{}, nil, slog.New(slog.DiscardHandler)); err == nil {
			t.Errorf("no error for %+v", rule)
		}
	}
}

func TestAlertTemplates(t *testing.T) {
	rule := newRule(t, &rules.Group{Name: "g", Labels: labels{"team": "{{ $labels.owner }}"}}, rules.Rule{
		Alert: "A", Expr: "up", For: 2 * time.Minute,
		Labels: labels{"severity": "{{ if gt $value 5.0 }}page{{ else }}info{{ end }}", "host": "{{ $labels.host | toUpper }}", "empty": "{{ $labels.none }}"},
		Annotations: labels{
			"summary": "{{ $labels.__name__ }} {{ $labels.host }} {{ $labels.severity }} {{ $labels.alertname }}: {{ $value }}",
			"since":   "{{ (now | toTime).Sub $activeAt }}",
			"static":  "text",
		},
	})
	series := labels{"__name__": "up", "host": "a", "owner": "ops"}
	want := labels{"alertname": "A", "alertgroup": "g", "severity": "info", "host": "A", "exported_host": "a", "owner": "ops", "team": "ops"}
	for minute, annotations := range []labels{
		{"summary": "up a info A: 0", "since": "0s", "static": "text"},
		{"summary": "up a info A: 1", "since": "1m0s", "static": "text"},
		{"summary": "up a info A: 2", "since": "2m0s", "static": "text"},
	} {
		if _, err := evalRule(rule, evalTime.Add(time.Duration(minute)*time.Minute), result(sample(float64(minute), series))); err != nil {
			t.Fatal(err)
		}
		alerts := rule.Alerts()
		if len(alerts) != 1 || !reflect.DeepEqual(alerts[0].Labels, want) || !reflect.DeepEqual(alerts[0].Annotations, annotations) {
			t.Errorf("minute %d: alerts = %+v\nwant labels %v, annotations %v", minute, alerts, want, annotations)
		}
	}
	// A resolved alert keeps its last annotations, a new one has its own start.
	for minute, since := range map[int]string{3: "2m0s"} {
		if _, err := evalRule(rule, evalTime.Add(time.Duration(minute)*time.Minute), none); err != nil {
			t.Fatal(err)
		}
		if got := rule.Alerts()[0].Annotations["since"]; got != since {
			t.Errorf("resolved alert: since = %s, want %s", got, since)
		}
	}
	if _, err := evalRule(rule, evalTime.Add(4*time.Minute), result(sample(4, series))); err != nil {
		t.Fatal(err)
	}
	if got := rule.Alerts()[0].Annotations["since"]; got != "0s" {
		t.Errorf("alert that starts again: since = %s, want 0s", got)
	}
}

func TestAlertTemplateErrors(t *testing.T) {
	failing := func(context.Context, string) ([]datasource.Sample, error) { return nil, errors.New("refused") }
	answering := func(context.Context, string) ([]datasource.Sample, error) { return up.Samples, nil }
	eval := func(t *testing.T, rule *evaluation.AlertingRule, query template.QueryFunc) (evaluation.Outcome, error) {
		t.Helper()
		return rule.Eval(context.Background(), evalTime, up, query)
	}

	t.Run("query in a label", func(t *testing.T) {
		rule := newRule(t, &rules.Group{Name: "g"}, rules.Rule{Alert: "A", Labels: labels{"l": `{{ query "x" | first | value }}`}})
		if _, err := eval(t, rule, answering); err != nil {
			t.Fatal(err)
		}
		before := rule.Alerts()
		outcome, err := eval(t, rule, failing)
		if err == nil || !strings.Contains(err.Error(), `label "l"`) || outcome.Changes != nil {
			t.Errorf("outcome = %+v, error = %v", outcome, err)
		}
		if after := rule.Alerts(); before[0].Labels["l"] != "1" || !reflect.DeepEqual(after, before) {
			t.Errorf("alerts = %+v, want them unchanged: %+v", after, before)
		}
	})
	t.Run("the alert fires anyway", func(t *testing.T) {
		rule := newRule(t, &rules.Group{Name: "g"}, rules.Rule{
			Alert: "A", Labels: labels{"l": "{{ .Typo }}"}, Annotations: labels{"a": `{{ query "x" }}`, "ok": "{{ $value }}"},
		})
		outcome, err := eval(t, rule, failing)
		if err != nil || len(outcome.TemplateErrors) != 2 || len(outcome.Changes) != 1 {
			t.Fatalf("outcome = %+v, error = %v", outcome, err)
		}
		alert := outcome.Changes[0].Alert
		if alert.State != evaluation.Firing || !strings.Contains(alert.Labels["l"], "<error expanding template") ||
			!strings.Contains(alert.Annotations["a"], "refused") || alert.Annotations["ok"] != "1" {
			t.Errorf("alert = %+v", alert)
		}
	})
	t.Run("the program stops", func(t *testing.T) {
		rule := newRule(t, &rules.Group{Name: "g"}, rules.Rule{Alert: "A", Annotations: labels{"a": `{{ query "x" }}`}})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := rule.Eval(ctx, evalTime, up, failing); !errors.Is(err, context.Canceled) || len(rule.Alerts()) != 0 {
			t.Errorf("error = %v, alerts = %+v", err, rule.Alerts())
		}
	})
}

func TestGroupTemplateQueries(t *testing.T) {
	two := result(sample(1, labels{"host": "a"}), sample(1, labels{"host": "b"}))
	group := func(annotation string) rules.Group {
		return rules.Group{Name: "g", Rules: []rules.Rule{{Alert: "A", Expr: "up", Annotations: labels{"a": annotation}}}}
	}
	t.Run("sent once with the options of the rule", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := &fakeQuerier{answer: func(context.Context, datasource.Query) (datasource.Result, error) { return two, nil }}
			g := group(`{{ query "x" | first | value }}`)
			g.Headers = []rules.Header{{Name: "A", Value: "b"}}
			_, logs := runGroup(t, g, evaluation.Options{Delay: 30 * time.Second}, f, 2*time.Minute)
			if len(f.queries) != 4 {
				t.Fatalf("got %d queries in 2 evaluations, want 4", len(f.queries))
			}
			want := f.queries[0]
			want.Expr = "x"
			if !reflect.DeepEqual(f.queries[1], want) {
				t.Errorf("query = %+v, want %+v", f.queries[1], want)
			}
			if !strings.Contains(logs, "annotations=map[a:1]") {
				t.Errorf("logs = %s", logs)
			}
		})
	})
	t.Run("partial", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := &fakeQuerier{answer: func(_ context.Context, q datasource.Query) (datasource.Result, error) {
				return datasource.Result{Samples: two.Samples, Partial: q.Expr == "x"}, nil
			}}
			_, logs := runGroup(t, group(`{{ query "x" }}`), evaluation.Options{}, f, time.Minute)
			if !strings.Contains(logs, "count=2") || !strings.Contains(logs, "the result is partial") {
				t.Errorf("logs = %s", logs)
			}
		})
	})
	t.Run("limited to the interval", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := &fakeQuerier{answer: func(ctx context.Context, q datasource.Query) (datasource.Result, error) {
				if q.Expr == "up" {
					return two, nil
				}
				<-ctx.Done()
				return none, ctx.Err()
			}}
			g, _ := runGroup(t, group(`{{ query $labels.host }}`), evaluation.Options{}, f, 150*time.Second)
			if alerts := g.Rules()[0].Alerts(); len(alerts) != 2 || alerts[0].State != evaluation.Firing {
				t.Errorf("alerts = %+v, want two firing", alerts)
			}
			evaluations := 0
			for _, q := range f.queries {
				if q.Expr == "up" {
					evaluations++
				}
			}
			if evaluations < 2 {
				t.Errorf("got %d evaluations, the first one blocks the group", evaluations)
			}
		})
	})
}

func TestConfigExternal(t *testing.T) {
	c, err := config.Parse("c.yml", []byte("external_url: https://a.example.com/alerts/\nexternal_labels: {region: eu}\n"+inSource()))
	want := template.External{URL: "https://a.example.com/alerts", Path: "/alerts", Labels: labels{"region": "eu"}}
	if err != nil || !reflect.DeepEqual(c.External, want) {
		t.Fatalf("external = %+v, %v, want %+v", c, err, want)
	}
	for text, want := range map[string]string{
		"external_url: example.com":      "invalid external_url",
		"external_url: 'http://u:p@a'":   "invalid external_url",
		"external_url: 'http://a/?q=1'":  "invalid external_url",
		"external_labels: {__name__: a}": "invalid label name",
		"external_labels: [a]":           `invalid value for "labels"`,
	} {
		if _, err := config.Parse("c.yml", []byte(text+"\n"+inSource())); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error = %v, want %q", text, err, want)
		}
	}
}

func TestEngineTemplateData(t *testing.T) {
	// The type of the group is only known from its data source.
	address := answer(t, 200, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1,"3"]}]}}`)
	c, err := config.Parse("c.yml", []byte("external_labels: {region: eu}\ndatasources: [{name: l, type: victorialogs, url: '"+address+"'}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	group := rules.Group{Name: "g", Datasource: "l", Interval: time.Minute, Rules: []rules.Rule{{
		Alert: "A", Expr: "* | stats count() n", Annotations: labels{"a": "{{ $type }} {{ $externalLabels.region }}"},
	}}}
	engine, err := evaluation.New(c, []rules.File{{Groups: []rules.Group{group}}}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	g := engine.Groups()[0]
	g.Eval(context.Background(), time.Now())
	if alerts := g.Rules()[0].Alerts(); len(alerts) != 1 || alerts[0].Annotations["a"] != "vlogs eu" {
		t.Errorf("alerts = %+v", alerts)
	}
	group.Rules[0].Annotations = labels{"a": "{{"}
	if _, err := evaluation.New(c, []rules.File{{Groups: []rules.Group{group}}}, slog.New(slog.DiscardHandler)); err == nil {
		t.Error("no error for an invalid template")
	}
}
