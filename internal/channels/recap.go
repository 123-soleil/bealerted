package channels

import (
	"context"
	"fmt"
	"maps"
	"sync/atomic"

	"github.com/prometheus/common/model"

	"github.com/bealerted/bealerted/internal/alertmanager"
	"github.com/bealerted/bealerted/internal/dispatch"
	"github.com/bealerted/bealerted/internal/recap"
)

// The texts of a recap, which are already written: they are not templates.
const (
	recapTitle   = `{{ .CommonAnnotations.title }}`
	recapText    = `{{ .CommonAnnotations.text }}`
	recapMessage = recapTitle + "\n\n" + recapText
	recapHTML    = `{{ .CommonAnnotations.html | safeHtml }}`
	recapURL     = `{{ .CommonAnnotations.url }}`
)

// SendRecap sends a recap to a channel, and tries again until the context is done or the server
// refuses it. It is not in the counters of the notifications.
func (s *Set) SendRecap(ctx context.Context, receiver string, channel alertmanager.Channel, r recap.Message) error {
	settings, err := withRecap(channel.Config)
	if err != nil {
		return err
	}
	channel.Config = settings
	sender, err := newSender(channel, s.agent)
	if err != nil {
		return err
	}
	e := &entry{sender, settings, &counters{}, &last{changes: &atomic.Uint64{}}, &events{}}
	log := s.log.With("recap", r.Data.Name, "receiver", receiver, "channel", channel.String())
	m := newMessage(s.template, dispatch.Notification{
		Receiver: receiver, Channel: channel, GroupKey: fmt.Sprintf("recap/%q/%d", r.Data.Name, r.Data.To.UnixNano()),
		GroupLabels: model.LabelSet{}, RouteLabels: model.LabelSet{}, Memory: map[string]string{},
	}, log)
	m.data.CommonAnnotations = map[string]string{"title": r.Title, "text": r.Text, "html": r.HTML, "url": r.Data.URL}
	m.content = struct {
		Version string `json:"version"`
		Type    string `json:"type"`
		Title   string `json:"title"`
		Text    string `json:"text"`
		recap.Data
	}{"1", "recap", r.Title, r.Text, r.Data}
	_, _, err = e.deliver(ctx, m)
	return err
}

// withRecap returns the settings of a channel, with the texts of a recap in place of those of
// the alerts. Who receives it, and what does not depend on the alerts, does not change.
func withRecap(config any) (any, error) {
	switch c := config.(type) {
	case alertmanager.Discord:
		c.Content, c.Title, c.Message = "", recapTitle, recapText
		return c, nil
	case alertmanager.Email:
		c.Headers = maps.Clone(c.Headers)
		if c.Headers == nil {
			c.Headers = map[string]string{}
		}
		c.Headers["Subject"], c.Text, c.HTML, c.ThreadByDate = recapTitle, recapText, recapHTML, ""
		return c, nil
	case alertmanager.Mattermost:
		c.Text, c.Card, c.Attachments, c.Priority = "", "", nil, alertmanager.MattermostPriority{}
		c.MattermostAttachment = alertmanager.MattermostAttachment{Fallback: recapTitle, Title: recapTitle, TitleLink: recapURL, Text: recapText}
		return c, nil
	case alertmanager.MSTeams:
		c.Title, c.Summary, c.Text = recapTitle, recapTitle, recapText
		return c, nil
	case alertmanager.Pushover:
		c.Title, c.Message, c.HTML, c.URL, c.URLTitle = recapTitle, recapText, false, recapURL, ""
		return c, nil
	case alertmanager.RocketChat:
		c.Title, c.TitleLink, c.Text, c.MessageText, c.ImageURL, c.ThumbURL, c.Fields, c.Actions = recapTitle, recapURL, recapText, "", "", "", nil, nil
		return c, nil
	case alertmanager.Slack:
		c.Title, c.TitleLink, c.Pretext, c.Text, c.MessageText, c.Footer = recapTitle, recapURL, "", recapText, "", ""
		c.Fallback, c.CallbackID, c.ImageURL, c.ThumbURL, c.Fields, c.Actions = recapTitle, "", "", "", nil, nil
		c.UpdateMessage, c.PostUpdatesToThread = false, false
		return c, nil
	case alertmanager.SNS:
		c.Subject, c.Message = recapTitle, recapText
		if c.PhoneNumber != "" {
			c.Subject, c.Message = "", recapMessage
		}
		return c, nil
	case alertmanager.Telegram:
		c.Message, c.ParseMode = recapMessage, ""
		return c, nil
	case alertmanager.Webex:
		c.Message = recapMessage
		return c, nil
	case alertmanager.Webhook:
		return c, nil // It gets the data.
	case alertmanager.WeChat:
		c.Message = recapMessage
		return c, nil
	case alertmanager.Apprise:
		c.Title, c.Message, c.Type = recapTitle, recapText, "info"
		if c.Format == "html" {
			c.Message = recapHTML
		}
		return c, nil
	case alertmanager.DingTalk:
		c.Title, c.Message, c.Mentions = recapTitle, recapText, ""
		return c, nil
	case alertmanager.Feishu:
		c.Title, c.Message, c.Color = recapTitle, recapText, "blue"
		return c, nil
	case alertmanager.GoogleChat:
		c.Text, c.ThreadKey = recapMessage, ""
		return c, nil
	case alertmanager.Gotify:
		c.Title, c.Message, c.ClickURL = recapTitle, recapText, recapURL
		return c, nil
	case alertmanager.Line:
		c.Message = recapMessage
		return c, nil
	case alertmanager.Matrix:
		c.Text = recapMessage
		if c.HTML != "" {
			c.HTML = "<p><b>" + recapTitle + "</b></p>" + recapHTML
		}
		return c, nil
	case alertmanager.NextcloudTalk:
		c.Message = recapMessage
		return c, nil
	case alertmanager.Ntfy:
		c.Title, c.Message, c.Tags, c.ClickURL = recapTitle, recapText, "bar_chart", recapURL
		return c, nil
	case alertmanager.Signal:
		c.Message, c.Styled = recapMessage, false
		return c, nil
	case alertmanager.SMS:
		c.Message = recapMessage
		return c, nil
	case alertmanager.Zulip:
		c.Topic, c.Message = "Recaps", "**"+recapTitle+"**\n\n"+recapText
		return c, nil
	}
	return nil, fmt.Errorf("the channel %T cannot have a recap", config)
}
