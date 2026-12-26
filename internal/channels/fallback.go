package channels

import (
	"cmp"
	"maps"
	"strconv"

	"github.com/prometheus/common/model"

	"github.com/bealerted/bealerted/internal/alertmanager"
	"github.com/bealerted/bealerted/internal/dispatch"
)

// fallbackLabel is the label of the route that tells the templates and the webhooks for which
// receiver a fallback is used.
const fallbackLabel = "fallback_for"

// asFallback returns the channel and the notification with a text that tells for which receiver
// the fallback is used. The results are those of the same channel.
func (s *Set) asFallback(e *entry, n dispatch.Notification) (*entry, dispatch.Notification, error) {
	n.RouteLabels = maps.Clone(n.RouteLabels)
	if n.RouteLabels == nil {
		n.RouteLabels = model.LabelSet{}
	}
	n.RouteLabels[fallbackLabel] = model.LabelValue(n.FallbackFor)
	n.Channel.Config = withFallback(e.settings, n.FallbackFor)
	marked, err := newSender(n.Channel, s.agent)
	return &entry{marked, e.settings, e.counters, e.last, e.events}, n, err
}

// withFallback returns the settings of a channel, whose title or message starts with the name of
// the receiver that failed. A webhook only has the label of the route, as its content may have any
// form.
func withFallback(config any, receiver string) any {
	// The name is written as a text of a template: its own braces must not be one.
	mark := "{{ " + strconv.Quote("[Fallback for "+receiver+"] ") + " }}"
	switch c := config.(type) {
	case alertmanager.Discord:
		c.Title = mark + c.Title
		return c
	case alertmanager.Email:
		c.Headers = maps.Clone(c.Headers)
		if c.Headers == nil {
			c.Headers = map[string]string{}
		}
		c.Headers["Subject"] = mark + cmp.Or(c.Headers["Subject"], defaultSubject)
		return c
	case alertmanager.Jira:
		c.Summary.Template = mark + c.Summary.Template
		if own, ok := c.Fields["summary"].(string); ok {
			c.Fields = maps.Clone(c.Fields)
			c.Fields["summary"] = mark + own
		}
		return c
	case alertmanager.Mattermost:
		if len(c.Attachments) > 0 {
			c.Text = mark + c.Text
		} else {
			c.Title = mark + c.Title
		}
		c.Fallback = mark + c.Fallback
		return c
	case alertmanager.MSTeams:
		c.Title, c.Summary = mark+c.Title, mark+c.Summary
		return c
	case alertmanager.Opsgenie:
		c.Message = mark + c.Message
		return c
	case alertmanager.PagerDuty:
		c.Description = mark + c.Description
		return c
	case alertmanager.Pushover:
		c.Title = mark + c.Title
		return c
	case alertmanager.RocketChat:
		c.Title = mark + c.Title
		return c
	case alertmanager.Slack:
		c.Title, c.Fallback = mark+c.Title, mark+c.Fallback
		return c
	case alertmanager.SNS:
		if c.PhoneNumber != "" {
			c.Message = mark + c.Message
		} else {
			c.Subject = mark + c.Subject
		}
		return c
	case alertmanager.Telegram:
		c.Message = mark + c.Message
		return c
	case alertmanager.VictorOps:
		c.EntityDisplayName, c.StateMessage = mark+c.EntityDisplayName, mark+c.StateMessage
		return c
	case alertmanager.Webex:
		c.Message = mark + c.Message
		return c
	case alertmanager.WeChat:
		c.Message = mark + c.Message
		return c
	case alertmanager.Apprise:
		c.Title = mark + c.Title
		return c
	case alertmanager.DingTalk:
		c.Title = mark + c.Title
		return c
	case alertmanager.Feishu:
		c.Title = mark + c.Title
		return c
	case alertmanager.GoogleChat:
		c.Text = mark + c.Text
		return c
	case alertmanager.Gotify:
		c.Title = mark + c.Title
		return c
	case alertmanager.Line:
		c.Message = mark + c.Message
		return c
	case alertmanager.Matrix:
		c.Text = mark + c.Text
		if c.HTML != "" {
			c.HTML = mark + c.HTML
		}
		return c
	case alertmanager.NextcloudTalk:
		c.Message = mark + c.Message
		return c
	case alertmanager.Ntfy:
		c.Title = mark + c.Title
		return c
	case alertmanager.Signal:
		c.Message = mark + c.Message
		return c
	case alertmanager.SMS:
		c.Message = mark + c.Message
		return c
	case alertmanager.Zulip:
		c.Message = mark + c.Message
		return c
	}
	return config // The webhooks and incident.io have the label.
}
