package alertmanager

import (
	"cmp"
	"slices"
	"strings"
	"time"

	commoncfg "github.com/prometheus/common/config"
	"go.yaml.in/yaml/v3"

	"github.com/bealerted/bealerted/internal/document"
)

// Incidentio sends to an alert source of incident.io. The token is in HTTP.
type Incidentio struct {
	HTTP                 *commoncfg.HTTPClientConfig
	SendResolved         bool             `yaml:"send_resolved"`
	URL                  *URL             `yaml:"url"`
	URLFile              string           `yaml:"url_file"`
	AlertSourceToken     commoncfg.Secret `yaml:"alert_source_token"`
	AlertSourceTokenFile string           `yaml:"alert_source_token_file"`
	// MaxAlerts is zero without a limit.
	MaxAlerts uint64            `yaml:"max_alerts"`
	Timeout   time.Duration     `yaml:"timeout"`
	Metadata  map[string]string `yaml:"metadata"`
}

// PagerDuty opens and resolves incidents. The keys are templates. A service key selects
// the first version of the API, a routing key the second one.
type PagerDuty struct {
	HTTP           *commoncfg.HTTPClientConfig
	SendResolved   bool             `yaml:"send_resolved"`
	ServiceKey     commoncfg.Secret `yaml:"service_key"`
	ServiceKeyFile string           `yaml:"service_key_file"`
	RoutingKey     commoncfg.Secret `yaml:"routing_key"`
	RoutingKeyFile string           `yaml:"routing_key_file"`
	// URL is only for the second version.
	URL         *URL           `yaml:"url"`
	Client      string         `yaml:"client"`
	ClientURL   string         `yaml:"client_url"`
	Description string         `yaml:"description"`
	Details     map[string]any `yaml:"details"`
	Source      string         `yaml:"source"`
	Severity    string         `yaml:"severity"`
	Class       string         `yaml:"class"`
	Component   string         `yaml:"component"`
	Group       string         `yaml:"group"`
	Timeout     time.Duration  `yaml:"timeout"`
	Images      []PagerDutyImage
	Links       []PagerDutyLink
}

// PagerDutyImage is shown in an incident.
type PagerDutyImage struct {
	Src  string `yaml:"src"`
	Alt  string `yaml:"alt"`
	Href string `yaml:"href"`
}

// PagerDutyLink is shown in an incident.
type PagerDutyLink struct {
	Href string `yaml:"href"`
	Text string `yaml:"text"`
}

// Opsgenie opens and closes alerts of Opsgenie. The key is a template.
type Opsgenie struct {
	HTTP         *commoncfg.HTTPClientConfig
	SendResolved bool              `yaml:"send_resolved"`
	APIURL       *URL              `yaml:"api_url"`
	APIKey       commoncfg.Secret  `yaml:"api_key"`
	APIKeyFile   string            `yaml:"api_key_file"`
	Message      string            `yaml:"message"`
	Description  string            `yaml:"description"`
	Source       string            `yaml:"source"`
	Details      map[string]string `yaml:"details"`
	Entity       string            `yaml:"entity"`
	// Actions and Tags are separated by commas.
	Actions  string `yaml:"actions"`
	Tags     string `yaml:"tags"`
	Note     string `yaml:"note"`
	Priority string `yaml:"priority"`
	// UpdateAlerts changes the texts of an alert that is already open.
	UpdateAlerts bool `yaml:"update_alerts"`
	Responders   []OpsgenieResponder
}

// OpsgenieResponder is who handles an alert.
type OpsgenieResponder struct {
	ID       string `yaml:"id"`
	Name     string `yaml:"name"`
	Username string `yaml:"username"`
	// Type may be teams: Name has then several teams, separated by commas.
	Type string `yaml:"type"`
}

// VictorOps sends to VictorOps, now called Splunk On-Call.
type VictorOps struct {
	HTTP              *commoncfg.HTTPClientConfig
	SendResolved      bool              `yaml:"send_resolved"`
	APIURL            *URL              `yaml:"api_url"`
	APIKey            commoncfg.Secret  `yaml:"api_key"`
	APIKeyFile        string            `yaml:"api_key_file"`
	RoutingKey        string            `yaml:"routing_key"`
	MessageType       string            `yaml:"message_type"`
	StateMessage      string            `yaml:"state_message"`
	EntityDisplayName string            `yaml:"entity_display_name"`
	MonitoringTool    string            `yaml:"monitoring_tool"`
	CustomFields      map[string]string `yaml:"custom_fields"`
}

// Jira creates, updates, closes and reopens issues.
type Jira struct {
	HTTP         *commoncfg.HTTPClientConfig
	SendResolved bool `yaml:"send_resolved"`
	APIURL       *URL `yaml:"api_url"`
	// APIType is auto, cloud or datacenter.
	APIType     string `yaml:"api_type"`
	Project     string `yaml:"project"`
	Summary     JiraText
	Description JiraText
	Labels      []string `yaml:"labels"`
	Priority    string   `yaml:"priority"`
	IssueType   string   `yaml:"issue_type"`
	// The transitions and the resolution are not templates.
	ReopenTransition  string            `yaml:"reopen_transition"`
	ResolveTransition string            `yaml:"resolve_transition"`
	WontFixResolution string            `yaml:"wont_fix_resolution"`
	ReopenDuration    document.Duration `yaml:"reopen_duration"`
	// Fields are the other fields of the issue. Their texts are templates.
	Fields map[string]any `yaml:"fields"`
}

// JiraText is a text that an update of the issue may leave alone.
type JiraText struct {
	Template string `yaml:"template"`
	// EnableUpdate is nil if the text is updated.
	EnableUpdate *bool `yaml:"enable_update"`
}

// textMap checks the templates in the values of a mapping.
func (p *parser) textMap(n *yaml.Node, what string) {
	for name, n := range document.Children(n) {
		p.templates.check(p, n, what+" "+name)
	}
}

func (p *parser) incidentio(n *yaml.Node) Incidentio {
	c := Incidentio{SendResolved: true}
	found := p.channel(n, "incidentio", &c, &c.HTTP, nil)
	p.NotNegative(found["timeout"], "timeout", c.Timeout < 0)
	p.oneOf(n, found, "url")
	p.textMap(found["metadata"], "metadata")
	p.orFile(found, "alert_source_token")
	switch own := !document.IsNull(document.Resolve(found["http_config"])); {
	case c.AlertSourceToken == "" && c.AlertSourceTokenFile == "":
		if c.HTTP.Authorization == nil {
			p.Errorf(n, "alert_source_token is required, or authorization in http_config")
		}
	case own && (c.HTTP.BasicAuth != nil || c.HTTP.Authorization != nil || c.HTTP.OAuth2 != nil):
		p.Errorf(n, "alert_source_token cannot be used with another authentication in http_config")
	default:
		// The token replaces the global authentication.
		c.HTTP.BasicAuth, c.HTTP.OAuth2 = nil, nil
		c.HTTP.Authorization = &commoncfg.Authorization{Type: "Bearer", Credentials: c.AlertSourceToken, CredentialsFile: c.AlertSourceTokenFile}
	}
	return c
}

// The default details of an incident of PagerDuty.
var pagerDutyDetails = map[string]string{
	"firing":       `{{ .Alerts.Firing | toJson }}`,
	"resolved":     `{{ .Alerts.Resolved | toJson }}`,
	"num_firing":   `{{ .Alerts.Firing | len }}`,
	"num_resolved": `{{ .Alerts.Resolved | len }}`,
}

func (p *parser) pagerduty(n *yaml.Node) PagerDuty {
	c := PagerDuty{
		SendResolved: true, Description: use("pagerduty.default.description"),
		Client: use("pagerduty.default.client"), ClientURL: use("pagerduty.default.clientURL"),
	}
	var images, links *yaml.Node
	found := p.channel(n, "pagerduty", &c, &c.HTTP, map[string]any{"images": &images, "links": &links},
		"client", "client_url", "description", "source", "severity", "class", "component", "group")
	p.NotNegative(found["timeout"], "timeout", c.Timeout < 0)
	c.URL = cmp.Or(c.URL, p.global.PagerDutyURL)
	for _, name := range []string{"service_key", "routing_key"} {
		p.orFile(found, name)
		p.templates.checkSecret(p, found[name], name)
	}
	if first(found, "routing_key", "routing_key_file", "service_key", "service_key_file") == nil {
		p.Errorf(n, "routing_key or service_key is required")
	}
	p.payload(found["details"], "details")
	details := map[string]any{}
	for name, text := range pagerDutyDetails {
		details[name] = text
	}
	for name, value := range c.Details {
		details[name] = value
	}
	c.Details = details
	c.Source = cmp.Or(c.Source, c.Client)
	for _, item := range p.Items(images, "images") {
		var image PagerDutyImage
		p.texts(p.Struct(item, "images", &image, nil), "src", "alt", "href")
		c.Images = append(c.Images, image)
	}
	for _, item := range p.Items(links, "links") {
		var link PagerDutyLink
		p.texts(p.Struct(item, "links", &link, nil), "href", "text")
		c.Links = append(c.Links, link)
	}
	if document.IsNull(document.Resolve(links)) {
		c.Links = []PagerDutyLink{{Href: use("__runbook_first"), Text: "Runbook"}}
	}
	return c
}

var opsgenieTypes = []string{"team", "teams", "user", "escalation", "schedule"}

func (p *parser) opsgenie(n *yaml.Node) Opsgenie {
	c := Opsgenie{
		SendResolved: true, Message: use("opsgenie.default.message"),
		Description: p.body("opsgenie.default.description"), Source: use("opsgenie.default.source"),
	}
	var responders *yaml.Node
	found := p.channel(n, "opsgenie", &c, &c.HTTP, map[string]any{"responders": &responders},
		"message", "description", "source", "entity", "actions", "tags", "note", "priority")
	g := &p.global
	c.APIURL = cmp.Or(c.APIURL, g.OpsgenieAPIURL)
	p.orFile(found, "api_key")
	p.templates.checkSecret(p, found["api_key"], "api_key")
	inherit(&c.APIKey, &c.APIKeyFile, g.OpsgenieAPIKey, g.OpsgenieAPIKeyFile)
	if c.APIKey == "" && c.APIKeyFile == "" {
		p.Errorf(n, "api_key is required, here or as opsgenie_api_key in global")
	}
	p.textMap(found["details"], "details")
	for _, item := range p.Items(responders, "responders") {
		var r OpsgenieResponder
		p.texts(p.Struct(item, "responders", &r, nil), "id", "name", "username", "type")
		if r.ID == "" && r.Name == "" && r.Username == "" {
			p.Errorf(item, "id, name or username is required in responders")
		}
		if !strings.Contains(r.Type, "{{") {
			if r.Type = strings.ToLower(r.Type); !slices.Contains(opsgenieTypes, r.Type) {
				p.Errorf(item, "the type of a responder must be one of: %s", strings.Join(opsgenieTypes, ", "))
			}
		}
		c.Responders = append(c.Responders, r)
	}
	return c
}

// The fields that VictorOps defines.
var victorOpsFields = []string{"routing_key", "message_type", "state_message", "entity_display_name", "monitoring_tool", "entity_id", "entity_state"}

func (p *parser) victorops(n *yaml.Node) VictorOps {
	c := VictorOps{
		SendResolved: true, MessageType: "CRITICAL", StateMessage: p.body("victorops.default.state_message"),
		EntityDisplayName: use("victorops.default.entity_display_name"), MonitoringTool: use("victorops.default.monitoring_tool"),
	}
	found := p.channel(n, "victorops", &c, &c.HTTP, nil, "routing_key", "message_type", "state_message", "entity_display_name", "monitoring_tool")
	g := &p.global
	c.APIURL = cmp.Or(c.APIURL, g.VictorOpsAPIURL)
	p.orFile(found, "api_key")
	inherit(&c.APIKey, &c.APIKeyFile, g.VictorOpsAPIKey, g.VictorOpsAPIKeyFile)
	if c.APIKey == "" && c.APIKeyFile == "" {
		p.Errorf(n, "api_key is required, here or as victorops_api_key in global")
	}
	if c.RoutingKey == "" {
		p.Errorf(n, "routing_key is required")
	}
	p.textMap(found["custom_fields"], "custom_fields")
	for _, name := range victorOpsFields {
		if _, exists := c.CustomFields[name]; exists {
			p.Errorf(found["custom_fields"], "%s cannot be in custom_fields", name)
		}
	}
	return c
}

func (p *parser) jira(n *yaml.Node) Jira {
	c := Jira{
		SendResolved: true, APIType: "auto", Priority: use("jira.default.priority"),
		Summary: JiraText{Template: use("jira.default.summary")}, Description: JiraText{Template: p.body("jira.default.description")},
	}
	var summary, description *yaml.Node
	found := p.channel(n, "jira", &c, &c.HTTP, map[string]any{"summary": &summary, "description": &description}, "project", "priority", "issue_type")
	p.NotNegative(found["reopen_duration"], "reopen_duration", c.ReopenDuration < 0)
	c.APIURL = cmp.Or(c.APIURL, p.global.JiraAPIURL)
	if c.APIURL == nil {
		p.Errorf(n, "api_url is required, here or as jira_api_url in global")
	}
	if !slices.Contains([]string{"auto", "cloud", "datacenter"}, c.APIType) {
		p.Errorf(found["api_type"], "api_type must be auto, cloud or datacenter")
	}
	if c.Project == "" {
		p.Errorf(n, "project is required")
	}
	if c.IssueType == "" {
		p.Errorf(n, "issue_type is required")
	}
	p.jiraText(summary, "summary", &c.Summary)
	p.jiraText(description, "description", &c.Description)
	for _, label := range p.Items(found["labels"], "labels") {
		p.templates.check(p, label, "labels")
	}
	p.payload(found["fields"], "fields")
	return c
}

// jiraText reads a template, or a mapping that has one.
func (p *parser) jiraText(n *yaml.Node, name string, text *JiraText) {
	switch n = document.Resolve(n); {
	case n == nil:
	case n.Kind == yaml.MappingNode:
		p.texts(p.Struct(n, name, text, nil), "template")
	default:
		if err := n.Decode(&text.Template); err != nil {
			p.FieldError(n, name, err)
		}
		if document.IsNull(n) {
			text.Template = ""
		}
		p.templates.check(p, n, name)
	}
}
