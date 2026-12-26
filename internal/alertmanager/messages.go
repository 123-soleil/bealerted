package alertmanager

import (
	"cmp"
	"time"

	commoncfg "github.com/prometheus/common/config"
	"go.yaml.in/yaml/v3"

	"github.com/bealerted/bealerted/internal/document"
)

// Mattermost sends to a Mattermost webhook. The message has the attachments of the
// list, or else the one described by the other settings.
type Mattermost struct {
	HTTP                 *commoncfg.HTTPClientConfig
	SendResolved         bool   `yaml:"send_resolved"`
	WebhookURL           *URL   `yaml:"webhook_url"`
	WebhookURLFile       string `yaml:"webhook_url_file"`
	Channel              string `yaml:"channel"`
	Username             string `yaml:"username"`
	IconURL              string `yaml:"icon_url"`
	IconEmoji            string `yaml:"icon_emoji"`
	Type                 string `yaml:"type"`
	MattermostAttachment `yaml:",inline"`
	Attachments          []MattermostAttachment
	// Card is a text in Markdown, shown on the side.
	Card     string
	Priority MattermostPriority
}

// MattermostAttachment is a block of a message.
type MattermostAttachment struct {
	Fallback   string `yaml:"fallback"`
	Color      string `yaml:"color"`
	Pretext    string `yaml:"pretext"`
	Text       string `yaml:"text"`
	AuthorName string `yaml:"author_name"`
	AuthorLink string `yaml:"author_link"`
	AuthorIcon string `yaml:"author_icon"`
	Title      string `yaml:"title"`
	TitleLink  string `yaml:"title_link"`
	ThumbURL   string `yaml:"thumb_url"`
	Footer     string `yaml:"footer"`
	FooterIcon string `yaml:"footer_icon"`
	ImageURL   string `yaml:"image_url"`
	Fields     []Field
}

// MattermostPriority is how a message stands out. Only Priority is a template.
type MattermostPriority struct {
	// Priority is urgent, important or standard once expanded. It may be empty.
	Priority                string `yaml:"priority"`
	RequestedAck            bool   `yaml:"requested_ack"`
	PersistentNotifications bool   `yaml:"persistent_notifications"`
}

// Webex sends to a room of Cisco Webex. The token of the bot is in HTTP.
type Webex struct {
	HTTP         *commoncfg.HTTPClientConfig
	SendResolved bool   `yaml:"send_resolved"`
	APIURL       *URL   `yaml:"api_url"`
	RoomID       string `yaml:"room_id"`
	Message      string `yaml:"message"`
}

// WeChat sends with an application of WeChat Work. The secret is a template.
type WeChat struct {
	HTTP          *commoncfg.HTTPClientConfig
	SendResolved  bool             `yaml:"send_resolved"`
	APIURL        *URL             `yaml:"api_url"`
	APISecret     commoncfg.Secret `yaml:"api_secret"`
	APISecretFile string           `yaml:"api_secret_file"`
	CorpID        string           `yaml:"corp_id"`
	AgentID       string           `yaml:"agent_id"`
	ToUser        string           `yaml:"to_user"`
	ToParty       string           `yaml:"to_party"`
	ToTag         string           `yaml:"to_tag"`
	Message       string           `yaml:"message"`
	// MessageType is text or markdown.
	MessageType string `yaml:"message_type"`
}

// Pushover sends to the phones of a user or of a group. The keys are templates.
type Pushover struct {
	HTTP         *commoncfg.HTTPClientConfig
	SendResolved bool             `yaml:"send_resolved"`
	UserKey      commoncfg.Secret `yaml:"user_key"`
	UserKeyFile  string           `yaml:"user_key_file"`
	Token        commoncfg.Secret `yaml:"token"`
	TokenFile    string           `yaml:"token_file"`
	Title        string           `yaml:"title"`
	Message      string           `yaml:"message"`
	URL          string           `yaml:"url"`
	URLTitle     string           `yaml:"url_title"`
	Device       string           `yaml:"device"`
	Sound        string           `yaml:"sound"`
	Priority     string           `yaml:"priority"`
	Retry        time.Duration    `yaml:"retry"`
	Expire       time.Duration    `yaml:"expire"`
	TTL          time.Duration    `yaml:"ttl"`
	// If HTML is true, the message is an HTML template.
	HTML      bool `yaml:"html"`
	Monospace bool `yaml:"monospace"`
}

// SNS publishes with Amazon SNS, to one of a topic, a phone number and a target.
type SNS struct {
	HTTP         *commoncfg.HTTPClientConfig
	SendResolved bool `yaml:"send_resolved"`
	// APIURL is empty to use the address of the region.
	APIURL      string            `yaml:"api_url"`
	TopicARN    string            `yaml:"topic_arn"`
	PhoneNumber string            `yaml:"phone_number"`
	TargetARN   string            `yaml:"target_arn"`
	Subject     string            `yaml:"subject"`
	Message     string            `yaml:"message"`
	Attributes  map[string]string `yaml:"attributes"`
	// UseAWSHTTPClient reads the certificates given by the AWS configuration.
	UseAWSHTTPClient bool `yaml:"use_aws_http_client"`
	AWS              AWS
}

// AWS is how to log in to Amazon. What is missing comes from the environment, the files
// of AWS or the machine.
type AWS struct {
	Region             string            `yaml:"region"`
	AccessKey          string            `yaml:"access_key"`
	SecretKey          commoncfg.Secret  `yaml:"secret_key"`
	Profile            string            `yaml:"profile"`
	RoleARN            string            `yaml:"role_arn"`
	ExternalID         string            `yaml:"external_id"`
	SessionName        string            `yaml:"session_name"`
	Tags               map[string]string `yaml:"tags"`
	UseFIPSSTSEndpoint bool              `yaml:"use_fips_sts_endpoint"`
}

var mattermostTexts = []string{
	"fallback", "color", "pretext", "text", "author_name", "author_link", "author_icon", "title", "title_link",
	"thumb_url", "footer", "footer_icon", "image_url",
}

func (p *parser) mattermost(n *yaml.Node) Mattermost {
	c := Mattermost{SendResolved: true, Username: use("mattermost.default.username")}
	main := &c.MattermostAttachment
	*main = MattermostAttachment{
		Color: use("mattermost.default.color"), Text: p.body("mattermost.default.text"), Title: use("mattermost.default.title"),
		TitleLink: use("mattermost.default.titlelink"), Fallback: use("mattermost.default.fallback"),
	}
	var fields, attachments, props, priority *yaml.Node
	found := p.channel(n, "mattermost", &c, &c.HTTP, map[string]any{
		"fields": &fields, "attachments": &attachments, "props": &props, "priority": &priority,
	}, append([]string{"channel", "username", "icon_url", "icon_emoji", "type"}, mattermostTexts...)...)
	p.orFile(found, "webhook_url")
	if c.WebhookURL == nil && c.WebhookURLFile == "" {
		c.WebhookURL, c.WebhookURLFile = p.global.MattermostWebhookURL, p.global.MattermostWebhookURLFile
	}
	if c.WebhookURL == nil && c.WebhookURLFile == "" {
		p.Errorf(n, "webhook_url is required, here or as mattermost_webhook_url in global")
	}
	main.Fields = p.fields(fields, true)
	for _, item := range p.Items(attachments, "attachments") {
		var (
			one    MattermostAttachment
			fields *yaml.Node
		)
		p.texts(p.Struct(item, "attachments", &one, map[string]any{"fields": &fields}), mattermostTexts...)
		one.Fields = p.fields(fields, true)
		c.Attachments = append(c.Attachments, one)
	}
	if !document.IsNull(document.Resolve(props)) {
		p.texts(p.Fields(props, "props", map[string]any{"card": &c.Card}), "card")
	}
	if !document.IsNull(document.Resolve(priority)) {
		p.texts(p.Struct(priority, "priority", &c.Priority, nil), "priority")
	}
	return c
}

func (p *parser) webex(n *yaml.Node) Webex {
	c := Webex{SendResolved: true, Message: p.body("webex.default.message")}
	p.channel(n, "webex", &c, &c.HTTP, nil, "message", "room_id")
	c.APIURL = cmp.Or(c.APIURL, p.global.WebexAPIURL)
	if c.RoomID == "" {
		p.Errorf(n, "room_id is required")
	}
	if c.HTTP.Authorization == nil {
		p.Errorf(n, "the token of the bot is required, as authorization in http_config")
	}
	return c
}

func (p *parser) wechat(n *yaml.Node) WeChat {
	c := WeChat{
		Message: p.body("wechat.default.message"), ToUser: use("wechat.default.to_user"), ToParty: use("wechat.default.to_party"),
		ToTag: use("wechat.default.to_tag"), AgentID: use("wechat.default.agent_id"),
	}
	found := p.channel(n, "wechat", &c, &c.HTTP, nil, "corp_id", "agent_id", "to_user", "to_party", "to_tag", "message")
	g := &p.global
	c.APIURL = cmp.Or(c.APIURL, g.WeChatAPIURL)
	p.orFile(found, "api_secret")
	p.templates.checkSecret(p, found["api_secret"], "api_secret")
	inherit(&c.APISecret, &c.APISecretFile, g.WeChatAPISecret, g.WeChatAPISecretFile)
	if c.APISecret == "" && c.APISecretFile == "" {
		p.Errorf(n, "api_secret is required, here or as wechat_api_secret in global")
	}
	if c.CorpID = cmp.Or(c.CorpID, g.WeChatAPICorpID); c.CorpID == "" {
		p.Errorf(n, "corp_id is required, here or as wechat_api_corp_id in global")
	}
	if c.MessageType = cmp.Or(c.MessageType, "text"); c.MessageType != "text" && c.MessageType != "markdown" {
		p.Errorf(found["message_type"], "message_type must be text or markdown")
	}
	return c
}

func (p *parser) pushover(n *yaml.Node) Pushover {
	c := Pushover{
		SendResolved: true, Title: use("pushover.default.title"), Message: p.body("pushover.default.message"), URL: use("pushover.default.url"),
		Priority: `{{ if eq .Status "firing" }}2{{ else }}0{{ end }}`, Retry: time.Minute, Expire: time.Hour,
	}
	found := p.channel(n, "pushover", &c, &c.HTTP, nil, "title", "message", "url", "url_title", "device", "sound", "priority")
	for _, name := range []string{"user_key", "token"} {
		p.oneOf(n, found, name)
		p.templates.checkSecret(p, found[name], name)
	}
	for name, value := range map[string]time.Duration{"retry": c.Retry, "expire": c.Expire, "ttl": c.TTL} {
		p.NotNegative(found[name], name, value < 0)
	}
	if c.HTML && c.Monospace {
		p.Errorf(found["monospace"], "monospace cannot be used with html")
	}
	return c
}

func (p *parser) sns(n *yaml.Node) SNS {
	c := SNS{SendResolved: true, Subject: use("sns.default.subject"), Message: p.body("sns.default.message")}
	var aws *yaml.Node
	found := p.channel(n, "sns", &c, &c.HTTP, map[string]any{"sigv4": &aws},
		"api_url", "topic_arn", "phone_number", "target_arn", "subject", "message")
	targets := 0
	for _, target := range []string{c.TopicARN, c.PhoneNumber, c.TargetARN} {
		if target != "" {
			targets++
		}
	}
	if targets != 1 {
		p.Errorf(n, "one of topic_arn, phone_number and target_arn is required")
	}
	p.payload(found["attributes"], "attributes")
	if document.IsNull(document.Resolve(aws)) {
		return c
	}
	// Alertmanager accepts a name of service, but always uses the one of SNS.
	var ignored string
	found = p.Struct(aws, "sigv4", &c.AWS, map[string]any{"service_name": &ignored})
	if (c.AWS.AccessKey == "") != (c.AWS.SecretKey == "") {
		p.Errorf(aws, "access_key and secret_key must be used together")
	}
	for _, name := range []string{"external_id", "session_name", "tags"} {
		if first(found, name) != nil && c.AWS.RoleARN == "" {
			p.Errorf(found[name], "%s can only be used with role_arn", name)
		}
	}
	return c
}
