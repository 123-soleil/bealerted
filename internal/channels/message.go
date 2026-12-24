package channels

import (
	"fmt"
	"log/slog"
	"unicode/utf8"

	amtemplate "github.com/prometheus/alertmanager/template"
	"github.com/prometheus/common/model"

	"github.com/bealerted/bealerted/internal/alertmanager"
	"github.com/bealerted/bealerted/internal/dispatch"
)

// message is a notification to write with the templates of a channel.
type message struct {
	dispatch.Notification
	data     *amtemplate.Data
	template *amtemplate.Template
	log      *slog.Logger
	// err is the first error of a template.
	err error
}

func newMessage(t *amtemplate.Template, n dispatch.Notification, log *slog.Logger) *message {
	m := &message{Notification: n, template: t, log: log}
	m.setData()
	return m
}

// setData gives the alerts to the templates.
func (m *message) setData() {
	m.data = m.template.Data(m.Receiver, m.GroupLabels, m.RouteLabels, string(m.Reason), m.Alerts...)
	amtemplate.MarkRouteLabelsRendered(m.data)
}

// text expands a template. After an error, it returns nothing.
func (m *message) text(template string) string {
	return m.expand(template, m.template.ExecuteTextString)
}

func (m *message) html(template string) string {
	return m.expand(template, m.template.ExecuteHTMLString)
}

func (m *message) expand(template string, execute func(string, any) (string, error)) string {
	if m.err != nil {
		return ""
	}
	text, err := execute(template, m.data)
	if err != nil {
		m.err = fmt.Errorf("invalid template: %w", err)
		return ""
	}
	return text
}

const ellipsis = "…"

// shorten limits a text to a number of characters: the servers refuse longer ones.
func (m *message) shorten(what, text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	m.log.Warn("the text is too long and is cut", "text", what, "max_characters", limit)
	return string([]rune(text)[:limit-1]) + ellipsis
}

// shortenBytes limits a text to a number of bytes.
func (m *message) shortenBytes(what, text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	m.log.Warn("the text is too long and is cut", "text", what, "max_bytes", limit)
	end := limit - len(ellipsis)
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + ellipsis
}

// color chooses a color from the status of the alerts.
func color[T any](m *message, firing, resolved T) T {
	if m.data.Status == string(model.AlertFiring) {
		return firing
	}
	return resolved
}

// field is a table cell of Slack and Rocket.Chat.
type field struct {
	Title string `json:"title,omitempty"`
	Value string `json:"value,omitempty"`
	Short bool   `json:"short"`
}

func (m *message) fields(list []alertmanager.Field, short bool) []field {
	var all []field
	for _, f := range list {
		one := field{m.text(f.Title), m.text(f.Value), short}
		if f.Short != nil {
			one.Short = *f.Short
		}
		all = append(all, one)
	}
	return all
}
