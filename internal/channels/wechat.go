package channels

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/bealerted/bealerted/internal/alertmanager"
)

type weChat struct {
	alertmanager.WeChat
	poster

	// The token is used for several notifications. It depends on the secret, which may
	// be different for each group of alerts.
	mu     sync.Mutex
	tokens map[string]weChatToken
}

type weChatToken struct {
	text    string
	expires time.Time
}

// weChatTokenLife is a bit less than the two hours of WeChat.
const weChatTokenLife = 115 * time.Minute

type weChatText struct {
	Content string `json:"content"`
}

type weChatAnswer struct {
	Code    int    `json:"errcode"`
	Message string `json:"errmsg"`
	Token   string `json:"access_token"`
}

func (c *weChat) prepare(m *message) (attempt, error) {
	secret, err := m.secret(c.APISecret, c.APISecretFile)
	if err != nil {
		return nil, err
	}
	login := url.Values{"corpid": {m.text(c.CorpID)}, "corpsecret": {secret}}.Encode()
	content := struct {
		ToUser   string     `json:"touser,omitempty"`
		ToParty  string     `json:"toparty,omitempty"`
		ToTag    string     `json:"totag,omitempty"`
		AgentID  string     `json:"agentid,omitempty"`
		Safe     string     `json:"safe"`
		Type     string     `json:"msgtype"`
		Text     weChatText `json:"text"`
		Markdown weChatText `json:"markdown"`
	}{ToUser: m.text(c.ToUser), ToParty: m.text(c.ToParty), ToTag: m.text(c.ToTag), AgentID: m.text(c.AgentID), Safe: "0", Type: c.MessageType}
	if c.MessageType == "markdown" {
		content.Markdown.Content = m.text(c.Message)
	} else {
		content.Text.Content = m.text(c.Message)
	}
	return func(ctx context.Context) error {
		token, err := c.token(ctx, login)
		if err != nil {
			return err
		}
		var answer weChatAnswer
		err = c.call(ctx, http.MethodPost, "message/send", url.Values{"access_token": {token}}.Encode(), content, &answer)
		if answer.Code == 40014 || answer.Code == 42001 {
			c.forget(login) // The token is no longer valid.
		}
		return err
	}, nil
}

func (c *weChat) token(ctx context.Context, login string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if token := c.tokens[login]; time.Now().Before(token.expires) {
		return token.text, nil
	}
	var answer weChatAnswer
	if err := c.call(ctx, http.MethodGet, "gettoken", login, nil, &answer); err != nil {
		return "", err
	}
	if answer.Token == "" {
		return "", permanent(errors.New("WeChat gives no token for this api_secret and corp_id"))
	}
	if c.tokens == nil {
		c.tokens = map[string]weChatToken{}
	}
	c.tokens[login] = weChatToken{answer.Token, time.Now().Add(weChatTokenLife)}
	return answer.Token, nil
}

func (c *weChat) forget(login string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.tokens, login)
}

// call sends a request. WeChat tells its errors with a successful status.
func (c *weChat) call(ctx context.Context, method, path, query string, body any, answer *weChatAnswer) error {
	u := under(c.APIURL, path)
	u.RawQuery = query
	send, err := c.request(request{method: method, address: u.String(), body: body, accept: func(r reply) error {
		if err := json.Unmarshal(r.body, answer); err != nil {
			return errors.New("the answer is not the one of WeChat")
		}
		switch answer.Code {
		case 0:
			return nil
		case -1, 40014, 42001: // WeChat is busy, or the token is no longer valid.
			return &failure{error: weChatError(answer)}
		}
		return permanent(weChatError(answer))
	}})
	if err != nil {
		return permanent(err)
	}
	return send(ctx)
}

func weChatError(answer *weChatAnswer) error {
	return fmt.Errorf("refused by WeChat: %s (%d)", cmp.Or(answer.Message, "no reason"), answer.Code)
}
