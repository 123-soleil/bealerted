package alertmanager

import (
	"cmp"
	"slices"
	"strings"

	commoncfg "github.com/prometheus/common/config"
	"go.yaml.in/yaml/v3"

	"github.com/bealerted/bealerted/internal/document"
)

// Alertmanager has none of the channels of this file.

// Matrix sends to a room of a Matrix server. The token is in HTTP.
type Matrix struct {
	HTTP            *commoncfg.HTTPClientConfig
	SendResolved    bool             `yaml:"send_resolved"`
	URL             *URL             `yaml:"url"`
	AccessToken     commoncfg.Secret `yaml:"access_token"`
	AccessTokenFile string           `yaml:"access_token_file"`
	// Room is an identifier that starts with !, or an alias that starts with #.
	Room string `yaml:"room"`
	Text string `yaml:"text"`
	// HTML is an HTML template. It may be empty.
	HTML string `yaml:"html"`
	// MessageType is text or notice.
	MessageType string `yaml:"message_type"`
}

// Zulip sends to a channel or to users, with a bot.
type Zulip struct {
	HTTP         *commoncfg.HTTPClientConfig
	SendResolved bool             `yaml:"send_resolved"`
	URL          *URL             `yaml:"url"`
	BotEmail     string           `yaml:"bot_email"`
	APIKey       commoncfg.Secret `yaml:"api_key"`
	APIKeyFile   string           `yaml:"api_key_file"`
	// Either Channel or To, a list of email addresses separated by commas, is set.
	Channel string `yaml:"channel"`
	To      string `yaml:"to"`
	Topic   string `yaml:"topic"`
	Message string `yaml:"message"`
}

// Signal sends with a server signal-cli-rest-api.
type Signal struct {
	HTTP         *commoncfg.HTTPClientConfig
	SendResolved bool `yaml:"send_resolved"`
	URL          *URL `yaml:"url"`
	// Number is the one of the sender. It is not a template.
	Number string `yaml:"number"`
	// To has numbers and groups separated by commas.
	To      string `yaml:"to"`
	Message string `yaml:"message"`
	// Styled is true if the message uses the formatting characters of the server.
	Styled bool `yaml:"styled"`
}

// NextcloudTalk sends to a conversation, as a user or as a bot.
type NextcloudTalk struct {
	HTTP          *commoncfg.HTTPClientConfig
	SendResolved  bool             `yaml:"send_resolved"`
	URL           *URL             `yaml:"url"`
	Username      string           `yaml:"username"`
	Password      commoncfg.Secret `yaml:"password"`
	PasswordFile  string           `yaml:"password_file"`
	BotSecret     commoncfg.Secret `yaml:"bot_secret"`
	BotSecretFile string           `yaml:"bot_secret_file"`
	Conversation  string           `yaml:"conversation"`
	Message       string           `yaml:"message"`
	Silent        bool             `yaml:"silent"`
}

// Apprise sends to an Apprise API server, which sends to other services.
type Apprise struct {
	HTTP         *commoncfg.HTTPClientConfig
	SendResolved bool `yaml:"send_resolved"`
	URL          *URL `yaml:"url"`
	// Key is a configuration stored by the server, and Tag chooses its services.
	Key string `yaml:"key"`
	Tag string `yaml:"tag"`
	// URLs are the addresses of the services, separated by commas, instead of Key.
	URLs     commoncfg.Secret `yaml:"urls"`
	URLsFile string           `yaml:"urls_file"`
	Title    string           `yaml:"title"`
	Message  string           `yaml:"message"`
	// Type is info, success, warning or failure once expanded.
	Type string `yaml:"type"`
	// Format is text, markdown or html.
	Format string `yaml:"format"`
}

// Feishu sends to the robot of a group of Feishu, or of Lark, its international version.
type Feishu struct {
	HTTP           *commoncfg.HTTPClientConfig
	SendResolved   bool             `yaml:"send_resolved"`
	WebhookURL     *URL             `yaml:"webhook_url"`
	WebhookURLFile string           `yaml:"webhook_url_file"`
	Secret         commoncfg.Secret `yaml:"secret"`
	SecretFile     string           `yaml:"secret_file"`
	Title          string           `yaml:"title"`
	Message        string           `yaml:"message"`
	Color          string           `yaml:"color"`
}

// DingTalk sends to the robot of a DingTalk group.
type DingTalk struct {
	HTTP           *commoncfg.HTTPClientConfig
	SendResolved   bool             `yaml:"send_resolved"`
	WebhookURL     *URL             `yaml:"webhook_url"`
	WebhookURLFile string           `yaml:"webhook_url_file"`
	Secret         commoncfg.Secret `yaml:"secret"`
	SecretFile     string           `yaml:"secret_file"`
	Title          string           `yaml:"title"`
	Message        string           `yaml:"message"`
	// Mentions has phone numbers separated by commas, or all.
	Mentions string `yaml:"mentions"`
}

// Line sends with an official account of LINE. The token is in HTTP.
type Line struct {
	HTTP            *commoncfg.HTTPClientConfig
	SendResolved    bool             `yaml:"send_resolved"`
	AccessToken     commoncfg.Secret `yaml:"access_token"`
	AccessTokenFile string           `yaml:"access_token_file"`
	// To has users, groups and rooms separated by commas.
	To      string `yaml:"to"`
	Message string `yaml:"message"`
	Silent  bool   `yaml:"silent"`
}

// server completes the address of a channel. It tells whether it is the one of global,
// as the global secrets must not go to another server.
func (p *parser) server(n *yaml.Node, address **URL, global *URL, setting string) bool {
	same := *address == nil || global != nil && (*address).Scheme == global.Scheme && (*address).Host == global.Host
	*address = cmp.Or(*address, global)
	if *address == nil {
		p.Errorf(n, "url is required, here or as %s in global", setting)
	}
	return same
}

func ownAuthentication(c *commoncfg.HTTPClientConfig) bool {
	return c.BasicAuth != nil || c.Authorization != nil || c.OAuth2 != nil
}

// bearer puts a token in the HTTP settings of a channel. It replaces the global
// authentication.
func (p *parser) bearer(n, own *yaml.Node, name string, http *commoncfg.HTTPClientConfig, token commoncfg.Secret, file string) {
	if !document.IsNull(document.Resolve(own)) && ownAuthentication(http) {
		p.Errorf(n, "%s cannot be used with another authentication in http_config", name)
		return
	}
	http.BasicAuth, http.OAuth2 = nil, nil
	http.Authorization = &commoncfg.Authorization{Type: "Bearer", Credentials: token, CredentialsFile: file}
}

func (p *parser) matrix(n *yaml.Node) Matrix {
	c := Matrix{SendResolved: true, Text: use("matrix.default.text"), HTML: use("matrix.default.html"), MessageType: "text"}
	found := p.channel(n, "matrix", &c, &c.HTTP, nil, "room", "text", "html")
	if first(found, "text") != nil && found["html"] == nil {
		c.HTML = "" // The applications would show the default HTML instead of the text.
	}
	p.orFile(found, "access_token")
	if p.server(n, &c.URL, p.global.MatrixURL, "matrix_url") {
		inherit(&c.AccessToken, &c.AccessTokenFile, p.global.MatrixAccessToken, p.global.MatrixAccessTokenFile)
	}
	if c.AccessToken == "" && c.AccessTokenFile == "" {
		p.Errorf(n, "access_token is required, here or as matrix_access_token in global, for the same server")
	}
	p.bearer(n, found["http_config"], "access_token", c.HTTP, c.AccessToken, c.AccessTokenFile)
	if c.Room == "" {
		p.Errorf(n, "room is required")
	} else if !strings.Contains(c.Room, "{{") && c.Room[0] != '!' && c.Room[0] != '#' {
		p.Errorf(found["room"], "room must be an identifier that starts with !, or an alias that starts with #")
	}
	if c.MessageType != "text" && c.MessageType != "notice" {
		p.Errorf(cmp.Or(found["message_type"], n), "message_type must be text or notice")
	}
	return c
}

func (p *parser) zulip(n *yaml.Node) Zulip {
	c := Zulip{SendResolved: true, Topic: use("zulip.default.topic"), Message: use("zulip.default.message")}
	found := p.channel(n, "zulip", &c, &c.HTTP, nil, "channel", "to", "topic", "message")
	g := &p.global
	p.orFile(found, "api_key")
	if p.server(n, &c.URL, g.ZulipURL, "zulip_url") {
		if c.BotEmail == "" || c.BotEmail == g.ZulipBotEmail {
			inherit(&c.APIKey, &c.APIKeyFile, g.ZulipAPIKey, g.ZulipAPIKeyFile)
		}
		c.BotEmail = cmp.Or(c.BotEmail, g.ZulipBotEmail)
	}
	if c.BotEmail == "" {
		p.Errorf(n, "bot_email is required, here or as zulip_bot_email in global, for the same server")
	}
	if c.APIKey == "" && c.APIKeyFile == "" {
		p.Errorf(n, "api_key is required, here or as zulip_api_key in global, for the same bot")
	}
	if (c.Channel == "") == (c.To == "") {
		p.Errorf(n, "one of channel and to is required")
	}
	return c
}

func (p *parser) signal(n *yaml.Node) Signal {
	c := Signal{SendResolved: true, Message: use("signal.default.message")}
	p.channel(n, "signal", &c, &c.HTTP, nil, "to", "message")
	p.server(n, &c.URL, p.global.SignalURL, "signal_url")
	if c.Number = cmp.Or(c.Number, p.global.SignalNumber); c.Number == "" {
		p.Errorf(n, "number is required, here or as signal_number in global")
	}
	if c.To == "" {
		p.Errorf(n, "to is required")
	}
	return c
}

func (p *parser) nextcloudtalk(n *yaml.Node) NextcloudTalk {
	c := NextcloudTalk{SendResolved: true, Message: use("nextcloudtalk.default.message")}
	found := p.channel(n, "nextcloudtalk", &c, &c.HTTP, nil, "conversation", "message")
	g := &p.global
	p.orFile(found, "password")
	p.orFile(found, "bot_secret")
	same := p.server(n, &c.URL, g.NextcloudURL, "nextcloud_url")
	bot := c.BotSecret != "" || c.BotSecretFile != ""
	switch {
	case bot && first(found, "username", "password", "password_file") != nil:
		p.Errorf(n, "bot_secret cannot be used with username and password")
	case bot:
	default:
		if same {
			if c.Username == "" || c.Username == g.NextcloudUsername {
				inherit(&c.Password, &c.PasswordFile, g.NextcloudPassword, g.NextcloudPasswordFile)
			}
			c.Username = cmp.Or(c.Username, g.NextcloudUsername)
		}
		if c.Username == "" || c.Password == "" && c.PasswordFile == "" {
			p.Errorf(n, "username and password, or bot_secret, are required, here or in global for the same server")
		}
	}
	if c.Conversation == "" {
		p.Errorf(n, "conversation is required")
	}
	return c
}

var (
	appriseTypes   = []string{"info", "success", "warning", "failure"}
	appriseFormats = []string{"text", "markdown", "html"}
)

func (p *parser) apprise(n *yaml.Node) Apprise {
	c := Apprise{
		SendResolved: true, Title: use("apprise.default.title"), Message: use("apprise.default.message"),
		Type: use("apprise.default.type"), Format: "text",
	}
	found := p.channel(n, "apprise", &c, &c.HTTP, nil, "key", "tag", "title", "message", "type")
	p.orFile(found, "urls")
	p.server(n, &c.URL, p.global.AppriseURL, "apprise_url")
	urls := c.URLs != "" || c.URLsFile != ""
	if (c.Key == "") != urls {
		p.Errorf(n, "one of key and urls is required")
	}
	if c.Tag != "" && urls {
		p.Errorf(found["tag"], "tag can only be used with key")
	}
	if !strings.Contains(c.Type, "{{") && !slices.Contains(appriseTypes, c.Type) {
		p.Errorf(cmp.Or(found["type"], n), "type must be one of: %s", strings.Join(appriseTypes, ", "))
	}
	if !slices.Contains(appriseFormats, c.Format) {
		p.Errorf(cmp.Or(found["format"], n), "format must be one of: %s", strings.Join(appriseFormats, ", "))
	}
	return c
}

func (p *parser) feishu(n *yaml.Node) Feishu {
	c := Feishu{
		SendResolved: true, Title: use("feishu.default.title"), Message: use("feishu.default.message"), Color: use("feishu.default.color"),
	}
	found := p.channel(n, "feishu", &c, &c.HTTP, nil, "title", "message", "color")
	p.oneOf(n, found, "webhook_url")
	p.orFile(found, "secret")
	return c
}

func (p *parser) dingtalk(n *yaml.Node) DingTalk {
	c := DingTalk{SendResolved: true, Title: use("dingtalk.default.title"), Message: use("dingtalk.default.message")}
	found := p.channel(n, "dingtalk", &c, &c.HTTP, nil, "title", "message", "mentions")
	p.oneOf(n, found, "webhook_url")
	p.orFile(found, "secret")
	return c
}

func (p *parser) line(n *yaml.Node) Line {
	c := Line{SendResolved: true, Message: use("line.default.message")}
	found := p.channel(n, "line", &c, &c.HTTP, nil, "to", "message")
	p.orFile(found, "access_token")
	inherit(&c.AccessToken, &c.AccessTokenFile, p.global.LineAccessToken, p.global.LineAccessTokenFile)
	if c.AccessToken == "" && c.AccessTokenFile == "" {
		p.Errorf(n, "access_token is required, here or as line_access_token in global")
	}
	p.bearer(n, found["http_config"], "access_token", c.HTTP, c.AccessToken, c.AccessTokenFile)
	if c.To == "" {
		p.Errorf(n, "to is required")
	}
	return c
}
