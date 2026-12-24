package alertmanager

import (
	"cmp"
	"strings"

	commoncfg "github.com/prometheus/common/config"
	"go.yaml.in/yaml/v3"

	"github.com/bealerted/bealerted/internal/document"
)

// SMS sends text messages. Alertmanager does not have it. Only one provider is not nil.
type SMS struct {
	HTTP         *commoncfg.HTTPClientConfig
	SendResolved bool `yaml:"send_resolved"`
	// To has phone numbers separated by commas. Free Mobile does not use it.
	To      string `yaml:"to"`
	Message string `yaml:"message"`
	// MaxLength is the number of characters after which the message is cut.
	MaxLength  int `yaml:"max_length"`
	FreeMobile *FreeMobile
	OVH        *OVH
	Twilio     *Twilio
}

// The settings of the providers are not templates.

// FreeMobile sends to the owner of a line of Free Mobile.
type FreeMobile struct {
	User         string           `yaml:"user"`
	Password     commoncfg.Secret `yaml:"password"`
	PasswordFile string           `yaml:"password_file"`
}

// OVH sends with an SMS account of OVHcloud.
type OVH struct {
	// Endpoint is ovh-eu or ovh-ca.
	Endpoint              string           `yaml:"endpoint"`
	ServiceName           string           `yaml:"service_name"`
	ApplicationKey        string           `yaml:"application_key"`
	ApplicationSecret     commoncfg.Secret `yaml:"application_secret"`
	ApplicationSecretFile string           `yaml:"application_secret_file"`
	ConsumerKey           commoncfg.Secret `yaml:"consumer_key"`
	ConsumerKeyFile       string           `yaml:"consumer_key_file"`
	// Sender is empty to use a short number.
	Sender string `yaml:"sender"`
}

// Twilio sends with a Twilio account.
type Twilio struct {
	AccountSID    string           `yaml:"account_sid"`
	AuthToken     commoncfg.Secret `yaml:"auth_token"`
	AuthTokenFile string           `yaml:"auth_token_file"`
	// Either From, a number or a name, or MessagingServiceSID is set.
	From                string `yaml:"from"`
	MessagingServiceSID string `yaml:"messaging_service_sid"`
}

// MaxSMS is the longest message that Twilio accepts.
const MaxSMS = 1600

func (p *parser) sms(n *yaml.Node) SMS {
	c := SMS{SendResolved: true, Message: use("sms.default.message"), MaxLength: 459}
	var free, ovh, twilio *yaml.Node
	found := p.channel(n, "sms", &c, &c.HTTP, map[string]any{"freemobile": &free, "ovh": &ovh, "twilio": &twilio}, "to", "message")
	if c.MaxLength < 1 || c.MaxLength > MaxSMS {
		p.Errorf(cmp.Or(found["max_length"], n), "max_length must be from 1 to %d", MaxSMS)
	}
	providers := 0
	// provider reads the settings of a provider, if they are there.
	provider := func(n *yaml.Node, name string, target any, required ...string) bool {
		if document.IsNull(document.Resolve(n)) {
			return false
		}
		providers++
		found := p.Struct(n, name, target, nil)
		for _, name := range required {
			if name, secret := strings.CutSuffix(name, "|file"); secret {
				p.oneOf(n, found, name)
			} else if first(found, name) == nil {
				p.Errorf(n, "%s is required", name)
			}
		}
		return true
	}
	if one := (FreeMobile{}); provider(free, "freemobile", &one, "user", "password|file") {
		c.FreeMobile = &one
	}
	if one := (OVH{Endpoint: "ovh-eu"}); provider(ovh, "ovh", &one, "service_name", "application_key", "application_secret|file", "consumer_key|file") {
		if one.Endpoint != "ovh-eu" && one.Endpoint != "ovh-ca" {
			p.Errorf(ovh, "endpoint must be ovh-eu or ovh-ca")
		}
		c.OVH = &one
	}
	if one := (Twilio{}); provider(twilio, "twilio", &one, "account_sid", "auth_token|file") {
		if (one.From == "") == (one.MessagingServiceSID == "") {
			p.Errorf(twilio, "one of from and messaging_service_sid is required")
		}
		c.Twilio = &one
	}
	switch {
	case providers != 1:
		p.Errorf(n, "one of freemobile, ovh and twilio is required")
	case c.FreeMobile != nil && c.To != "":
		p.Errorf(found["to"], "to cannot be used with freemobile, which only sends to its own line")
	case c.FreeMobile == nil && c.To == "":
		p.Errorf(n, "to is required")
	}
	return c
}
