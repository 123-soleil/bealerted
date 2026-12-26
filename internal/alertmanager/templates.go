package alertmanager

import (
	htmltemplate "html/template"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"text/template"
	"text/template/parse"

	amtemplate "github.com/prometheus/alertmanager/template"
	commoncfg "github.com/prometheus/common/config"
	"go.yaml.in/yaml/v3"

	"github.com/bealerted/bealerted/internal/document"
)

// ownDefaults are the default texts of the channels that Alertmanager does not have.
// They only use its templates and the functions of Go. The files can replace them.
const ownDefaults = runbookText + `
{{- define "__bealerted_text" }}{{ template "__runbook" . }}{{ if .Alerts.Firing }}Firing:
{{ template "__text_alert_list" .Alerts.Firing }}{{ end }}{{ if .Alerts.Resolved }}Resolved:
{{ template "__text_alert_list" .Alerts.Resolved }}{{ end }}{{ end }}
{{- define "googlechat.default.text" }}*{{ template "__subject" . }}*
{{ template "__bealerted_text" . }}{{ end }}
{{- define "gotify.default.title" }}{{ template "__subject" . }}{{ end }}
{{- define "gotify.default.message" }}{{ template "__bealerted_text" . }}{{ end }}
{{- define "ntfy.default.title" }}{{ template "__subject" . }}{{ end }}
{{- define "ntfy.default.message" }}{{ template "__bealerted_text" . }}{{ end }}
{{- define "ntfy.default.tags" }}{{ if eq .Status "firing" }}rotating_light{{ else }}white_check_mark{{ end }}{{ end }}
{{- define "__bealerted_message" }}{{ template "__subject" . }}
{{ template "__bealerted_text" . }}{{ end }}
{{- define "__bealerted_html_list" }}{{ range . }}<li>{{ range .Labels.SortedPairs }}<b>{{ .Name }}</b>={{ .Value }} {{ end }}
{{- range .Annotations.SortedPairs }}<br>{{ .Name }}: {{ .Value }}{{ end }}{{ if .GeneratorURL }}<br><a href="{{ .GeneratorURL }}">Source</a>{{ end }}</li>{{ end }}{{ end }}
{{- define "apprise.default.title" }}{{ template "__subject" . }}{{ end }}
{{- define "apprise.default.message" }}{{ template "__bealerted_text" . }}{{ end }}
{{- define "apprise.default.type" }}{{ if eq .Status "firing" }}failure{{ else }}success{{ end }}{{ end }}
{{- define "dingtalk.default.title" }}{{ template "__subject" . }}{{ end }}
{{- define "dingtalk.default.message" }}{{ template "__bealerted_text" . }}{{ end }}
{{- define "feishu.default.title" }}{{ template "__subject" . }}{{ end }}
{{- define "feishu.default.message" }}{{ template "__bealerted_text" . }}{{ end }}
{{- define "feishu.default.color" }}{{ if eq .Status "firing" }}red{{ else }}green{{ end }}{{ end }}
{{- define "line.default.message" }}{{ template "__bealerted_message" . }}{{ end }}
{{- define "matrix.default.text" }}{{ template "__bealerted_message" . }}{{ end }}
{{- define "matrix.default.html" }}<p><b>{{ template "__subject" . }}</b></p>{{ template "__runbook_html" . }}
{{- if .Alerts.Firing }}<p>Firing:</p><ul>{{ template "__bealerted_html_list" .Alerts.Firing }}</ul>{{ end }}
{{- if .Alerts.Resolved }}<p>Resolved:</p><ul>{{ template "__bealerted_html_list" .Alerts.Resolved }}</ul>{{ end }}{{ end }}
{{- define "nextcloudtalk.default.message" }}{{ template "__bealerted_message" . }}{{ end }}
{{- define "signal.default.message" }}{{ template "__bealerted_message" . }}{{ end }}
{{- define "sms.default.message" }}{{ template "__subject" . }}{{ range .Alerts }}{{ with or .Annotations.summary .Annotations.description }}
{{ . }}{{ end }}{{ end }}{{ end }}
{{- define "zulip.default.topic" }}{{ range $i, $value := .GroupLabels.SortedPairs.Values }}{{ if $i }} {{ end }}{{ $value }}{{ else }}Alerts{{ end }}{{ end }}
{{- define "zulip.default.message" }}**{{ template "__subject" . }}**
{{ template "__bealerted_text" . }}{{ end }}` + digestDefaults

// digestDefaults are the default texts of the digests, which have their own data.
const digestDefaults = `
{{- define "digest.default.title" }}{{ .Name }}: {{ if .Total }}{{ .Total }} alert{{ if ne .Total 1 }}s{{ end }}
{{- if .Firing }}, {{ .Firing }} still firing{{ end }}{{ else }}nothing to report{{ end }}{{ end }}
{{- define "__digest_period" }}From {{ .From.Format "2 Jan 2006 15:04" }} to {{ .To.Format "2 Jan 2006 15:04 MST" }}{{ end }}
{{- define "digest.default.text" }}{{ template "__digest_period" . }}
{{ if .Total }}{{ range .Top 20 }}
- {{ .Name }}: {{ .Count }}{{ if .Firing }} ({{ .Firing }} still firing){{ end }}{{ end }}{{ with .Others 20 }}
- and {{ . }} more{{ end }}{{ else }}
No alert fired.{{ end }}

{{ .URL }}{{ end }}
{{- define "digest.default.html" }}<p>{{ template "__digest_period" . }}</p>
{{ if .Total }}<ul>{{ range .Top 20 }}<li><b>{{ .Name }}</b>: {{ .Count }}{{ if .Firing }} ({{ .Firing }} still firing){{ end }}</li>
{{ end }}{{ with .Others 20 }}<li>and {{ . }} more</li>{{ end }}</ul>{{ else }}<p>No alert fired.</p>{{ end }}
<p><a href="{{ .URL }}">History of the alerts</a></p>{{ end }}`

// NewTemplate reads the default templates, then those of the files.
func NewTemplate(patterns []string) (*amtemplate.Template, error) {
	t, _, err := newTemplate(patterns)
	return t, err
}

func newTemplate(patterns []string) (*amtemplate.Template, *template.Template, error) {
	var (
		root       *template.Template
		defaultErr error
	)
	t, err := amtemplate.FromGlobs(patterns, func(text *template.Template, html *htmltemplate.Template) {
		root = text
		defaultErr = addOwn(text, html)
	})
	if err != nil {
		return nil, nil, err
	}
	if defaultErr != nil {
		return nil, nil, defaultErr
	}
	if err := addRunbookEmail(t, root); err != nil {
		return nil, nil, err
	}
	// The library requires an address.
	t.ExternalURL = &url.URL{}
	return t, root, nil
}

// templates checks the texts of the notifications.
type templates struct {
	// root has the default templates and those of the files. It is nil if they
	// cannot be read.
	root *template.Template
}

// loadTemplates reads the files of all the parsers. The first one is read last, as the last
// definition of a template wins.
func loadTemplates(parsers []*parser) {
	valid := true
	var last *parser // It has templates.
	for _, p := range slices.Backward(parsers) {
		n := p.sections.nodes["templates"]
		items := p.Items(n, "templates")
		if len(items) > 0 {
			last = p
		}
		for _, item := range items {
			var pattern string
			if err := item.Decode(&pattern); err != nil {
				p.FieldError(item, "templates", err)
				valid = false
				continue
			}
			pattern = commoncfg.JoinDir(p.directory, pattern)
			if _, err := filepath.Match(pattern, ""); err != nil {
				p.Errorf(item, "invalid pattern in templates")
				valid = false
				continue
			}
			if _, err := amtemplate.FromGlobs([]string{pattern}); err != nil {
				p.Errorf(item, "invalid template file: %w", err)
				valid = false
			}
			p.result.Templates = append(p.result.Templates, pattern)
		}
	}
	if !valid {
		return
	}
	if last == nil {
		last = parsers[0]
	}
	n, t := last.sections.nodes["templates"], last.templates
	loaded, root, err := newTemplate(last.result.Templates)
	if err != nil {
		last.Errorf(n, "invalid template files: %w", err)
		return
	}
	t.root = root
	last.result.Template = loaded
	for _, defined := range root.Templates() {
		if name := t.missing(defined); name != "" {
			last.Errorf(n, "template %q uses the template %q, which is not defined", defined.Name(), name)
		}
	}
}

// check reports the problem of a text written as a template. Without it, the
// notification would fail.
func (t *templates) check(p *parser, n *yaml.Node, what string) {
	if text, err := t.parse(n); err != nil {
		p.Errorf(n, "invalid template in %s: %w", what, err)
	} else if text != nil {
		if name := t.missing(text); name != "" {
			p.Errorf(n, "%s uses the template %q, which is not defined", what, name)
		}
	}
}

// checkSecret is like check, but does not show the text.
func (t *templates) checkSecret(p *parser, n *yaml.Node, what string) {
	if text, err := t.parse(n); err != nil || text != nil && t.missing(text) != "" {
		p.Errorf(n, "invalid template in %s", what)
	}
}

func (t *templates) parse(n *yaml.Node) (*template.Template, error) {
	n = document.Resolve(n)
	if t.root == nil || document.IsNull(n) || n.Kind != yaml.ScalarNode || !strings.Contains(n.Value, "{{") {
		return nil, nil
	}
	root, err := t.root.Clone()
	if err != nil {
		return nil, err
	}
	return root.New("").Parse(n.Value)
}

// missing returns the name of a template that is used but not defined.
func (t *templates) missing(text *template.Template) string {
	if text.Tree == nil {
		return ""
	}
	return missing(text, text.Root)
}

func missing(t *template.Template, n parse.Node) string {
	branch := func(b *parse.BranchNode) string {
		if name := missing(t, b.List); name != "" || b.ElseList == nil {
			return name
		}
		return missing(t, b.ElseList)
	}
	switch n := n.(type) {
	case *parse.ListNode:
		for _, child := range n.Nodes {
			if name := missing(t, child); name != "" {
				return name
			}
		}
	case *parse.IfNode:
		return branch(&n.BranchNode)
	case *parse.RangeNode:
		return branch(&n.BranchNode)
	case *parse.WithNode:
		return branch(&n.BranchNode)
	case *parse.TemplateNode:
		if t.Lookup(n.Name) == nil {
			return n.Name
		}
	}
	return ""
}
