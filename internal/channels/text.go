package channels

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"html"
	"maps"
	"strings"
	"sync/atomic"

	"github.com/prometheus/common/model"

	"github.com/bealerted/bealerted/internal/alertmanager"
	"github.com/bealerted/bealerted/internal/digest"
	"github.com/bealerted/bealerted/internal/dispatch"
)

// The texts, which are already written: they are not templates.
const (
	textTitle   = `{{ .CommonAnnotations.title }}`
	textText    = `{{ .CommonAnnotations.text }}`
	textMessage = textTitle + "\n\n" + textText
	textHTML    = `{{ .CommonAnnotations.html | safeHtml }}`
	textURL     = `{{ .CommonAnnotations.url }}`
)

// SendDigest sends a digest to a channel, and tries again until the context is done or the server
// refuses it. It is not in the counters of the notifications.
func (s *Set) SendDigest(ctx context.Context, receiver string, channel alertmanager.Channel, r digest.Message) error {
	_, err := s.sendText(ctx, receiver, channel, "digest", text{
		name:  r.Data.Name,
		title: r.Title, text: r.Text, html: r.HTML, url: r.Data.URL, topic: "Digests", tag: "bar_chart",
		key: fmt.Sprintf("digest/%q/%d", r.Data.Name, r.Data.To.UnixNano()),
		content: struct {
			Version string `json:"version"`
			Type    string `json:"type"`
			Title   string `json:"title"`
			Text    string `json:"text"`
			digest.Data
		}{"1", "digest", r.Title, r.Text, r.Data},
	})
	return err
}

// Text is a message that has nothing to do with an alert.
type Text struct {
	Title string `json:"title"`
	Text  string `json:"text"`
	// URL is an address to know more. It may be empty.
	URL string `json:"url"`
	// Details are only for the webhooks.
	Details map[string]string `json:"details"`
}

// SendText sends a message to a channel, like SendDigest. If only some of the recipients have it,
// this is not an error, as the others would get it again: missed tells why.
func (s *Set) SendText(ctx context.Context, receiver string, channel alertmanager.Channel, m Text) (missed, err error) {
	name := rand.Text()
	return s.sendText(ctx, receiver, channel, "message", text{
		name:  name,
		title: m.Title, text: m.Text, html: strings.ReplaceAll(html.EscapeString(m.Text), "\n", "<br>\n"), url: m.URL, topic: "Messages", tag: "speech_balloon",
		key: "message/" + name,
		content: struct {
			Version string `json:"version"`
			Type    string `json:"type"`
			Text
		}{"1", "message", m},
	})
}

// text is a content already written, without any alert.
type text struct {
	// name is for the log.
	name                   string
	title, text, html, url string
	// topic and tag are for the channels that have some, and key for those that gather messages.
	topic, tag, key string
	// content is for the webhooks.
	content any
}

func (s *Set) sendText(ctx context.Context, receiver string, channel alertmanager.Channel, kind string, t text) (missed, err error) {
	settings, err := withText(channel.Config, t.topic, t.tag)
	if err != nil {
		return nil, err
	}
	channel.Config = settings
	sender, err := newSender(channel, s.agent)
	if err != nil {
		return nil, err
	}
	e := &entry{sender, settings, &counters{}, &last{changes: &atomic.Uint64{}}, &events{}}
	log := s.log.With(kind, t.name, "receiver", receiver, "channel", channel.String())
	m := newMessage(s.template, dispatch.Notification{
		Receiver: receiver, Channel: channel, GroupKey: t.key,
		GroupLabels: model.LabelSet{}, RouteLabels: model.LabelSet{}, Memory: map[string]string{},
	}, log)
	m.data.CommonAnnotations = map[string]string{"title": t.title, "text": t.text, "html": t.html, "url": t.url}
	m.content = t.content
	_, problem, err := e.deliver(ctx, m)
	if errors.As(problem, new(*partial)) {
		return problem, err
	}
	return m.refused, err
}

// withText returns the settings of a channel, with a text already written in place of those of the
// alerts. Who receives it, and what does not depend on the alerts, does not change.
func withText(config any, topic, tag string) (any, error) {
	switch c := config.(type) {
	case alertmanager.Discord:
		c.Content, c.Title, c.Message = "", textTitle, textText
		return c, nil
	case alertmanager.Email:
		c.Headers = maps.Clone(c.Headers)
		if c.Headers == nil {
			c.Headers = map[string]string{}
		}
		c.Headers["Subject"], c.Text, c.HTML, c.ThreadByDate = textTitle, textText, textHTML, ""
		return c, nil
	case alertmanager.Mattermost:
		c.Text, c.Card, c.Attachments, c.Priority = "", "", nil, alertmanager.MattermostPriority{}
		c.MattermostAttachment = alertmanager.MattermostAttachment{Fallback: textTitle, Title: textTitle, TitleLink: textURL, Text: textText}
		return c, nil
	case alertmanager.MSTeams:
		c.Title, c.Summary, c.Text = textTitle, textTitle, textText
		return c, nil
	case alertmanager.Pushover:
		c.Title, c.Message, c.HTML, c.URL, c.URLTitle = textTitle, textText, false, textURL, ""
		return c, nil
	case alertmanager.RocketChat:
		c.Title, c.TitleLink, c.Text, c.MessageText, c.ImageURL, c.ThumbURL, c.Fields, c.Actions = textTitle, textURL, textText, "", "", "", nil, nil
		return c, nil
	case alertmanager.Slack:
		c.Title, c.TitleLink, c.Pretext, c.Text, c.MessageText, c.Footer = textTitle, textURL, "", textText, "", ""
		c.Fallback, c.CallbackID, c.ImageURL, c.ThumbURL, c.Fields, c.Actions = textTitle, "", "", "", nil, nil
		c.UpdateMessage, c.PostUpdatesToThread = false, false
		return c, nil
	case alertmanager.SNS:
		c.Subject, c.Message = textTitle, textText
		if c.PhoneNumber != "" {
			c.Subject, c.Message = "", textMessage
		}
		return c, nil
	case alertmanager.Telegram:
		c.Message, c.ParseMode = textMessage, ""
		return c, nil
	case alertmanager.Webex:
		c.Message = textMessage
		return c, nil
	case alertmanager.Webhook:
		return c, nil // It gets the data.
	case alertmanager.WeChat:
		c.Message = textMessage
		return c, nil
	case alertmanager.Apprise:
		c.Title, c.Message, c.Type = textTitle, textText, "info"
		if c.Format == "html" {
			c.Message = textHTML
		}
		return c, nil
	case alertmanager.DingTalk:
		c.Title, c.Message, c.Mentions = textTitle, textText, ""
		return c, nil
	case alertmanager.Feishu:
		c.Title, c.Message, c.Color = textTitle, textText, "blue"
		return c, nil
	case alertmanager.GoogleChat:
		c.Text, c.ThreadKey = textMessage, ""
		return c, nil
	case alertmanager.Gotify:
		c.Title, c.Message, c.ClickURL = textTitle, textText, textURL
		return c, nil
	case alertmanager.Line:
		c.Message = textMessage
		return c, nil
	case alertmanager.Matrix:
		c.Text = textMessage
		if c.HTML != "" {
			c.HTML = "<p><b>" + textTitle + "</b></p>" + textHTML
		}
		return c, nil
	case alertmanager.NextcloudTalk:
		c.Message = textMessage
		return c, nil
	case alertmanager.Ntfy:
		c.Title, c.Message, c.Tags, c.ClickURL = textTitle, textText, tag, textURL
		return c, nil
	case alertmanager.Signal:
		c.Message, c.Styled = textMessage, false
		return c, nil
	case alertmanager.SMS:
		c.Message = textMessage
		return c, nil
	case alertmanager.Zulip:
		c.Topic, c.Message = topic, "**"+textTitle+"**\n\n"+textText
		return c, nil
	}
	return nil, fmt.Errorf("the channel %T cannot have a message", config)
}
