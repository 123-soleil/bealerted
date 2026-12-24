package channels

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/bealerted/bealerted/internal/alertmanager"
)

type object map[string]any

type discord struct {
	alertmanager.Discord
	poster
}

func (c discord) prepare(m *message) (attempt, error) {
	type embed struct {
		Title       string `json:"title"`
		Description string `json:"description"`
		Color       int    `json:"color"`
	}
	to, err := address(c.WebhookURL, c.WebhookURLFile)
	if err != nil {
		return nil, err
	}
	// https://discord.com/developers/docs/resources/message#embed-object-embed-limits
	return c.request(request{address: to, body: struct {
		Content   string  `json:"content"`
		Embeds    []embed `json:"embeds"`
		Username  string  `json:"username,omitempty"`
		AvatarURL string  `json:"avatar_url,omitempty"`
	}{
		Content: m.shorten("content", m.text(c.Content), 2000),
		Embeds: []embed{{
			Title:       m.shorten("title", m.text(c.Title), 256),
			Description: m.shorten("message", m.text(c.Message), 4096),
			Color:       color(m, 0x992D22, 0x2ECC71),
		}},
		Username: c.Username, AvatarURL: c.AvatarURL,
	}})
}

// maxTeamsText keeps a message under the limit of Teams, which is 28 KB with the rest.
const maxTeamsText = 20_000

// teamsConnector sends to the old connectors of Microsoft Teams.
type teamsConnector struct {
	alertmanager.MSTeams
	poster
}

func (c teamsConnector) prepare(m *message) (attempt, error) {
	to, err := address(c.WebhookURL, c.WebhookURLFile)
	if err != nil {
		return nil, err
	}
	return c.request(request{
		address: to,
		body: object{
			"@context": "http://schema.org/extensions", "type": "MessageCard",
			"title": m.text(c.Title), "summary": m.text(c.Summary), "text": m.shortenBytes("text", m.text(c.Text), maxTeamsText),
			"themeColor": color(m, "8C1A1A", "2DC72D"),
		},
		// A connector may tell that Teams failed with a successful status.
		accept: func(r reply) error {
			if bytes.Contains(r.body, []byte("Microsoft Teams endpoint returned HTTP error")) {
				return fmt.Errorf("refused by Teams: %.300s", r.body)
			}
			return nil
		},
	})
}

// teamsWorkflow sends to the workflows of Microsoft Teams.
type teamsWorkflow struct {
	alertmanager.MSTeams
	poster
}

func (c teamsWorkflow) prepare(m *message) (attempt, error) {
	to, err := address(c.WebhookURL, c.WebhookURLFile)
	if err != nil {
		return nil, err
	}
	return c.request(request{address: to, body: object{
		"type": "message",
		"attachments": []object{{
			"contentType": "application/vnd.microsoft.card.adaptive",
			"contentUrl":  nil,
			"content": object{
				"$schema": "http://adaptivecards.io/schemas/adaptive-card.json",
				"type":    "AdaptiveCard",
				"version": "1.2",
				"body": []object{
					{
						"type": "TextBlock", "text": m.text(c.Title), "weight": "Bolder", "size": "Medium", "wrap": true,
						"style": "heading", "color": color(m, "Attention", "Good"),
					},
					{"type": "TextBlock", "text": m.shortenBytes("text", m.text(c.Text), maxTeamsText), "wrap": true},
				},
				"msteams": object{"width": "full"},
			},
		}},
	}})
}

type googleChat struct {
	alertmanager.GoogleChat
	poster
}

func (c googleChat) prepare(m *message) (attempt, error) {
	to, err := address(c.WebhookURL, c.WebhookURLFile)
	if err != nil {
		return nil, err
	}
	content := object{"text": m.shorten("text", m.text(c.Text), 4096)}
	if key := m.text(c.ThreadKey); key != "" {
		content["thread"] = object{"threadKey": key}
		u, err := url.Parse(to)
		if err != nil {
			return nil, errAddress
		}
		// Without this option, the key is ignored.
		u.RawQuery = strings.TrimPrefix(u.RawQuery+"&messageReplyOption=REPLY_MESSAGE_FALLBACK_TO_NEW_THREAD", "&")
		to = u.String()
	}
	return c.request(request{address: to, body: content})
}

type rocketChat struct {
	alertmanager.RocketChat
	poster
}

type rocketChatAction struct {
	Type               string `json:"type"`
	Text               string `json:"text,omitempty"`
	URL                string `json:"url,omitempty"`
	ImageURL           string `json:"image_url,omitempty"`
	IsWebView          bool   `json:"is_webview"`
	WebviewHeightRatio string `json:"webview_height_ratio,omitempty"`
	Msg                string `json:"msg,omitempty"`
	MsgInChatWindow    bool   `json:"msg_in_chat_window"`
	MsgProcessingType  string `json:"msg_processing_type,omitempty"`
}

type rocketChatAttachment struct {
	Title     string             `json:"title,omitempty"`
	TitleLink string             `json:"title_link,omitempty"`
	Text      string             `json:"text,omitempty"`
	ImageURL  string             `json:"image_url,omitempty"`
	ThumbURL  string             `json:"thumb_url,omitempty"`
	Color     string             `json:"color,omitempty"`
	Fields    []field            `json:"fields,omitempty"`
	Actions   []rocketChatAction `json:"actions,omitempty"`
}

func (c rocketChat) prepare(m *message) (attempt, error) {
	user, err := secret(c.TokenID, c.TokenIDFile)
	if err != nil {
		return nil, err
	}
	token, err := secret(c.Token, c.TokenFile)
	if err != nil {
		return nil, err
	}
	content := rocketChatAttachment{
		Title: m.shorten("title", m.text(c.Title), 1024), TitleLink: m.text(c.TitleLink), Text: m.text(c.Text),
		ImageURL: m.text(c.ImageURL), ThumbURL: m.text(c.ThumbURL), Color: m.text(c.Color), Fields: m.fields(c.Fields, c.ShortFields),
	}
	for _, a := range c.Actions {
		content.Actions = append(content.Actions, rocketChatAction{
			Type: "button", Text: m.text(a.Text), URL: m.text(a.URL), ImageURL: a.ImageURL, IsWebView: a.IsWebView,
			WebviewHeightRatio: a.WebviewHeightRatio, Msg: m.text(a.Msg), MsgInChatWindow: a.MsgInChatWindow, MsgProcessingType: a.MsgProcessingType,
		})
	}
	return c.request(request{
		address: c.APIURL.JoinPath("api/v1/chat.postMessage").String(),
		headers: map[string]string{"X-User-Id": user, "X-Auth-Token": token},
		body: struct {
			Channel     string                 `json:"channel,omitempty"`
			Text        string                 `json:"text,omitempty"`
			Emoji       string                 `json:"emoji,omitempty"`
			Avatar      string                 `json:"avatar,omitempty"`
			Attachments []rocketChatAttachment `json:"attachments"`
		}{m.text(c.Channel), m.text(c.MessageText), m.text(c.Emoji), m.text(c.IconURL), []rocketChatAttachment{content}},
		accept: func(r reply) error {
			var answer struct {
				Success bool
				Error   string
			}
			if err := json.Unmarshal(r.body, &answer); err != nil {
				return errors.New("the answer is not the one of a Rocket.Chat server")
			}
			if !answer.Success {
				return permanent(fmt.Errorf("refused by Rocket.Chat: %s", answer.Error))
			}
			return nil
		},
	})
}
