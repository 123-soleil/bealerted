package channels

import (
	"context"
	"fmt"
	"maps"
	"sync/atomic"

	"github.com/prometheus/common/model"

	"github.com/bealerted/bealerted/internal/alertmanager"
	"github.com/bealerted/bealerted/internal/digest"
	"github.com/bealerted/bealerted/internal/dispatch"
)

// The texts of a digest, which are already written: they are not templates.
const (
	digestTitle   = `{{ .CommonAnnotations.title }}`
	digestText    = `{{ .CommonAnnotations.text }}`
	digestMessage = digestTitle + "\n\n" + digestText
	digestHTML    = `{{ .CommonAnnotations.html | safeHtml }}`
	digestURL     = `{{ .CommonAnnotations.url }}`
)

// SendDigest sends a digest to a channel, and tries again until the context is done or the server
// refuses it. It is not in the counters of the notifications.
func (s *Set) SendDigest(ctx context.Context, receiver string, channel alertmanager.Channel, r digest.Message) error {
	settings, err := withDigest(channel.Config)
	if err != nil {
		return err
	}
	channel.Config = settings
	sender, err := newSender(channel, s.agent)
	if err != nil {
		return err
	}
	e := &entry{sender, settings, &counters{}, &last{changes: &atomic.Uint64{}}, &events{}}
	log := s.log.With("digest", r.Data.Name, "receiver", receiver, "channel", channel.String())
	m := newMessage(s.template, dispatch.Notification{
		Receiver: receiver, Channel: channel, GroupKey: fmt.Sprintf("digest/%q/%d", r.Data.Name, r.Data.To.UnixNano()),
		GroupLabels: model.LabelSet{}, RouteLabels: model.LabelSet{}, Memory: map[string]string{},
	}, log)
	m.data.CommonAnnotations = map[string]string{"title": r.Title, "text": r.Text, "html": r.HTML, "url": r.Data.URL}
	m.content = struct {
		Version string `json:"version"`
		Type    string `json:"type"`
		Title   string `json:"title"`
		Text    string `json:"text"`
		digest.Data
	}{"1", "digest", r.Title, r.Text, r.Data}
	_, _, err = e.deliver(ctx, m)
	return err
}

// withDigest returns the settings of a channel, with the texts of a digest in place of those of
// the alerts. Who receives it, and what does not depend on the alerts, does not change.
func withDigest(config any) (any, error) {
	switch c := config.(type) {
	case alertmanager.Discord:
		c.Content, c.Title, c.Message = "", digestTitle, digestText
		return c, nil
	case alertmanager.Email:
		c.Headers = maps.Clone(c.Headers)
		if c.Headers == nil {
			c.Headers = map[string]string{}
		}
		c.Headers["Subject"], c.Text, c.HTML, c.ThreadByDate = digestTitle, digestText, digestHTML, ""
		return c, nil
	case alertmanager.Mattermost:
		c.Text, c.Card, c.Attachments, c.Priority = "", "", nil, alertmanager.MattermostPriority{}
		c.MattermostAttachment = alertmanager.MattermostAttachment{Fallback: digestTitle, Title: digestTitle, TitleLink: digestURL, Text: digestText}
		return c, nil
	case alertmanager.MSTeams:
		c.Title, c.Summary, c.Text = digestTitle, digestTitle, digestText
		return c, nil
	case alertmanager.Pushover:
		c.Title, c.Message, c.HTML, c.URL, c.URLTitle = digestTitle, digestText, false, digestURL, ""
		return c, nil
	case alertmanager.RocketChat:
		c.Title, c.TitleLink, c.Text, c.MessageText, c.ImageURL, c.ThumbURL, c.Fields, c.Actions = digestTitle, digestURL, digestText, "", "", "", nil, nil
		return c, nil
	case alertmanager.Slack:
		c.Title, c.TitleLink, c.Pretext, c.Text, c.MessageText, c.Footer = digestTitle, digestURL, "", digestText, "", ""
		c.Fallback, c.CallbackID, c.ImageURL, c.ThumbURL, c.Fields, c.Actions = digestTitle, "", "", "", nil, nil
		c.UpdateMessage, c.PostUpdatesToThread = false, false
		return c, nil
	case alertmanager.SNS:
		c.Subject, c.Message = digestTitle, digestText
		if c.PhoneNumber != "" {
			c.Subject, c.Message = "", digestMessage
		}
		return c, nil
	case alertmanager.Telegram:
		c.Message, c.ParseMode = digestMessage, ""
		return c, nil
	case alertmanager.Webex:
		c.Message = digestMessage
		return c, nil
	case alertmanager.Webhook:
		return c, nil // It gets the data.
	case alertmanager.WeChat:
		c.Message = digestMessage
		return c, nil
	case alertmanager.Apprise:
		c.Title, c.Message, c.Type = digestTitle, digestText, "info"
		if c.Format == "html" {
			c.Message = digestHTML
		}
		return c, nil
	case alertmanager.DingTalk:
		c.Title, c.Message, c.Mentions = digestTitle, digestText, ""
		return c, nil
	case alertmanager.Feishu:
		c.Title, c.Message, c.Color = digestTitle, digestText, "blue"
		return c, nil
	case alertmanager.GoogleChat:
		c.Text, c.ThreadKey = digestMessage, ""
		return c, nil
	case alertmanager.Gotify:
		c.Title, c.Message, c.ClickURL = digestTitle, digestText, digestURL
		return c, nil
	case alertmanager.Line:
		c.Message = digestMessage
		return c, nil
	case alertmanager.Matrix:
		c.Text = digestMessage
		if c.HTML != "" {
			c.HTML = "<p><b>" + digestTitle + "</b></p>" + digestHTML
		}
		return c, nil
	case alertmanager.NextcloudTalk:
		c.Message = digestMessage
		return c, nil
	case alertmanager.Ntfy:
		c.Title, c.Message, c.Tags, c.ClickURL = digestTitle, digestText, "bar_chart", digestURL
		return c, nil
	case alertmanager.Signal:
		c.Message, c.Styled = digestMessage, false
		return c, nil
	case alertmanager.SMS:
		c.Message = digestMessage
		return c, nil
	case alertmanager.Zulip:
		c.Topic, c.Message = "Digests", "**"+digestTitle+"**\n\n"+digestText
		return c, nil
	}
	return nil, fmt.Errorf("the channel %T cannot have a digest", config)
}
