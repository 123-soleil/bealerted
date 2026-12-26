package alertmanager

import (
	htmltemplate "html/template"
	"net/url"
	"slices"
	"strings"
	"sync"
	"text/template"

	amtemplate "github.com/prometheus/alertmanager/template"
)

// maxRunbooks is how many different runbooks a notification shows.
const maxRunbooks = 5

// runbookNames are the annotations that may have the address of the runbook, the usual one first.
var runbookNames = []string{"runbook_url", "runbook"}

// Runbook returns the address of the runbook of an alert, or nothing. An annotation may have any
// text: only a web page can be a link.
func Runbook(annotations map[string]string) string {
	for _, name := range runbookNames {
		text := strings.TrimSpace(annotations[name])
		if strings.ContainsAny(text, " \t\r\n<>|\"`\\") {
			continue // It could be more than a link for a channel.
		}
		if u, err := url.Parse(text); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
			return text
		}
	}
	return ""
}

// runbooks returns the different runbooks of the alerts that fire: those that are over do not need
// one.
func runbooks(alerts amtemplate.Alerts) []string {
	var list []string
	for _, a := range alerts.Firing() {
		if address := Runbook(a.Annotations); address != "" && !slices.Contains(list, address) {
			if list = append(list, address); len(list) == maxRunbooks {
				break
			}
		}
	}
	return list
}

// addOwn adds what bealerted has in its templates. The names with __ are not for the users.
func addOwn(text *template.Template, html *htmltemplate.Template) error {
	functions := map[string]any{"__runbooks": runbooks}
	if _, err := text.Funcs(functions).Parse(ownDefaults); err != nil {
		return err
	}
	_, err := html.Funcs(functions).Parse(ownDefaults)
	return err
}

const (
	runbookText = `{{- define "__runbook" }}{{ range __runbooks .Alerts }}Runbook: {{ . }}
{{ end }}{{ end }}
{{- define "__runbook_first" }}{{ range $i, $address := __runbooks .Alerts }}{{ if not $i }}{{ $address }}{{ end }}{{ end }}{{ end }}
{{- define "__runbook_html" }}{{ range __runbooks .Alerts }}<p><a href="{{ . }}">Runbook</a></p>{{ end }}{{ end }}
`
	// runbookButton is next to the one of the email, with the same style.
	runbookButton = `{{ range __runbooks .Alerts }} <a href="{{ . }}" style="margin: 0; font-family: 'Helvetica Neue', Helvetica, Arial, sans-serif; box-sizing: border-box; font-size: 14px; text-decoration: none; color: #348eda; background-color: #fff; border: solid #348eda; border-width: 10px 20px; line-height: 2em; font-weight: bold; text-align: center; cursor: pointer; display: inline-block; border-radius: 5px;">Runbook</a>{{ end }}`

	emailTemplate = "email.default.html"
)

// defaults has the default templates, without those of the files.
var defaults = sync.OnceValue(func() *template.Template {
	var root *template.Template
	if _, err := amtemplate.FromGlobs(nil, func(text *template.Template, html *htmltemplate.Template) {
		root = text
		_ = addOwn(text, html)
	}); err != nil {
		return nil
	}
	return root
})

// isDefault tells whether no file replaces a default template.
func isDefault(root *template.Template, name string) bool {
	if root == nil || defaults() == nil {
		return false
	}
	used, first := root.Lookup(name), defaults().Lookup(name)
	return used != nil && first != nil && used.Root.String() == first.Root.String()
}

// addRunbookEmail adds the default email with the runbook, if no file replaces it.
func addRunbookEmail(t *amtemplate.Template, root *template.Template) error {
	if !isDefault(root, emailTemplate) {
		return nil
	}
	// The first link is the button that opens the alerts.
	content := strings.Replace(root.Lookup(emailTemplate).Root.String(), "</a>", "</a>"+runbookButton, 1)
	return t.Parse(strings.NewReader(`{{ define "__runbook_email" }}` + content + `{{ end }}`))
}

// body returns a default text of Alertmanager after the runbook of the alerts. It does not change
// what a file of the user replaces.
func (p *parser) body(name string) string {
	switch {
	case !isDefault(p.templates.root, name):
		return use(name)
	case name == emailTemplate:
		return use("__runbook_email")
	case name == "wechat.default.message": // It starts with its title.
		return use(name) + "\n" + use("__runbook")
	}
	return use("__runbook") + use(name)
}
