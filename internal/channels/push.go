package channels

import (
	"fmt"
	"strconv"
	"strings"

	amtemplate "github.com/prometheus/alertmanager/template"

	"github.com/bealerted/bealerted/internal/alertmanager"
)

type webhook struct {
	alertmanager.Webhook
	poster
}

func (c webhook) prepare(m *message) (attempt, error) {
	total := len(m.Alerts)
	if c.MaxAlerts > 0 && uint64(total) > c.MaxAlerts {
		m.Alerts = m.Alerts[:c.MaxAlerts]
		m.setData()
	}
	to, err := secret(c.URL, c.URLFile)
	if err != nil {
		return nil, err
	}
	// The format of Alertmanager.
	var body any = struct {
		*amtemplate.Data
		Version         string `json:"version"`
		GroupKey        string `json:"groupKey"`
		TruncatedAlerts int    `json:"truncatedAlerts"`
	}{m.data, "4", m.GroupKey, total - len(m.Alerts)}
	if c.Payload != nil {
		if body, err = amtemplate.DeepCopyWithTemplate(c.Payload, func(text string) (string, error) {
			return m.text(text), m.err
		}); err != nil {
			return nil, fmt.Errorf("invalid payload: %w", err)
		}
	}
	return c.request(request{address: m.text(to), body: body})
}

type gotify struct {
	alertmanager.Gotify
	poster
}

func (c gotify) prepare(m *message) (attempt, error) {
	token, err := secret(c.Token, c.TokenFile)
	if err != nil {
		return nil, err
	}
	text := strings.TrimSpace(m.text(c.Priority))
	priority, err := strconv.ParseUint(text, 10, 31)
	if err != nil {
		return nil, fmt.Errorf("invalid priority %q, want a positive number", text)
	}
	extras := object{}
	if c.Markdown {
		extras["client::display"] = object{"contentType": "text/markdown"}
	}
	if link := m.text(c.ClickURL); link != "" {
		extras["client::notification"] = object{"click": object{"url": link}}
	}
	return c.request(request{
		address: c.URL.JoinPath("message").String(),
		headers: map[string]string{"X-Gotify-Key": token},
		body: struct {
			Title    string `json:"title"`
			Message  string `json:"message"`
			Priority uint64 `json:"priority"`
			Extras   object `json:"extras,omitempty"`
		}{m.text(c.Title), m.text(c.Message), priority, extras},
	})
}

type ntfy struct {
	alertmanager.Ntfy
	poster
}

var ntfyPriorities = map[string]int{
	"1": 1, "2": 2, "3": 3, "4": 4, "5": 5, "min": 1, "low": 2, "default": 3, "high": 4, "max": 5, "urgent": 5,
}

// maxNtfyMessage is the size from which ntfy turns a message into a file.
const maxNtfyMessage = 4096

func (c ntfy) prepare(m *message) (attempt, error) {
	text := strings.TrimSpace(m.text(c.Priority))
	priority, exists := ntfyPriorities[text]
	if !exists {
		return nil, fmt.Errorf("invalid priority %q, want 1 to 5, min, low, default, high or max", text)
	}
	var tags []string
	for tag := range strings.SplitSeq(m.text(c.Tags), ",") {
		if tag = strings.TrimSpace(tag); tag != "" {
			tags = append(tags, tag)
		}
	}
	return c.request(request{address: c.URL.String(), body: struct {
		Topic    string   `json:"topic"`
		Title    string   `json:"title,omitempty"`
		Message  string   `json:"message"`
		Priority int      `json:"priority"`
		Tags     []string `json:"tags,omitempty"`
		Click    string   `json:"click,omitempty"`
		Icon     string   `json:"icon,omitempty"`
		Markdown bool     `json:"markdown,omitempty"`
	}{
		m.text(c.Topic), m.text(c.Title), m.shortenBytes("message", m.text(c.Message), maxNtfyMessage), priority, tags,
		m.text(c.ClickURL), m.text(c.IconURL), c.Markdown,
	}})
}
