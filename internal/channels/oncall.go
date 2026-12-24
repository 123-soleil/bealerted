package channels

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	amtemplate "github.com/prometheus/alertmanager/template"

	"github.com/bealerted/bealerted/internal/alertmanager"
)

type incidentio struct {
	alertmanager.Incidentio
	poster
}

// maxIncidentio is the size of a message that incident.io accepts.
const maxIncidentio = 512 << 10

func (c incidentio) prepare(m *message) (attempt, error) {
	to, err := address(c.URL, c.URLFile)
	if err != nil {
		return nil, err
	}
	total := len(m.Alerts)
	if c.MaxAlerts > 0 && uint64(total) > c.MaxAlerts {
		m.Alerts = m.Alerts[:c.MaxAlerts]
		m.setData()
	}
	content := struct {
		*amtemplate.Data
		Version         string            `json:"version"`
		GroupKey        string            `json:"groupKey"`
		TruncatedAlerts int               `json:"truncatedAlerts"`
		Metadata        map[string]string `json:"metadata,omitempty"`
	}{m.data, "1", m.GroupKey, total - len(m.Alerts), m.texts(c.Metadata)}
	if body, err := json.Marshal(content); err == nil && len(body) > maxIncidentio && len(m.data.Alerts) > 1 {
		m.log.Warn("the message is too long for incident.io, only its first alert is sent", "max_bytes", maxIncidentio)
		content.Alerts, content.TruncatedAlerts = content.Alerts[:1], total-1
	}
	return c.request(request{address: to, body: content})
}

type pagerDuty struct {
	alertmanager.PagerDuty
	poster
}

const (
	// pagerDutyV1 is the address of the first version of the API.
	pagerDutyV1 = "https://events.pagerduty.com/generic/2010-04-15/create_event.json"
	// maxPagerDuty is the size of an event that PagerDuty accepts.
	maxPagerDuty        = 512_000
	maxPagerDutySummary = 1024
)

func (c pagerDuty) prepare(m *message) (attempt, error) {
	details := map[string]any{}
	for name, value := range c.Details {
		var err error
		if details[name], err = m.value(value); err != nil {
			return nil, fmt.Errorf("invalid details: %w", err)
		}
	}
	event := "resolve"
	if m.firing() {
		event = "trigger"
	}
	r := request{address: c.URL.String()}
	build := c.eventV2
	if c.ServiceKey != "" || c.ServiceKeyFile != "" {
		build = c.eventV1
		r.address = pagerDutyV1
		r.refused = func(r reply) error {
			f := refusal(r)
			f.permanent = f.permanent && r.status != http.StatusForbidden // Too many requests.
			return f
		}
	}
	content, err := build(m, event, details)
	if err != nil {
		return nil, err
	}
	if body, err := json.Marshal(content); err == nil && len(body) > maxPagerDuty {
		m.log.Warn("the event is too long for PagerDuty, its details are not sent", "max_bytes", maxPagerDuty)
		clear(details)
		details["error"] = "Custom details have been removed because the original event exceeds the maximum size of 512KB"
	}
	r.body = content
	return c.request(r)
}

func (c pagerDuty) eventV1(m *message, event string, details map[string]any) (object, error) {
	key, err := m.secret(c.ServiceKey, c.ServiceKeyFile)
	if err == nil && key == "" {
		err = errors.New("the service key is empty")
	}
	content := object{
		"service_key": key, "event_type": event, "incident_key": m.groupID(),
		"description": m.shorten("description", m.text(c.Description), maxPagerDutySummary), "details": details,
	}
	if event == "trigger" {
		content["client"], content["client_url"] = m.text(c.Client), m.text(c.ClientURL)
	}
	return content, err
}

func (c pagerDuty) eventV2(m *message, event string, details map[string]any) (object, error) {
	key, err := m.secret(c.RoutingKey, c.RoutingKeyFile)
	if err == nil && key == "" {
		err = errors.New("the routing key is empty")
	}
	severity := "error"
	if c.Severity != "" {
		severity = m.text(c.Severity)
	}
	payload := object{
		"summary": m.shorten("description", m.text(c.Description), maxPagerDutySummary), "source": m.text(c.Source),
		"severity": severity, "custom_details": details,
	}
	content := object{
		"routing_key": key, "event_action": event, "dedup_key": m.groupID(), "payload": payload,
	}
	set := func(to object, name, template string) {
		if text := m.text(template); text != "" {
			to[name] = text
		}
	}
	set(payload, "class", c.Class)
	set(payload, "component", c.Component)
	set(payload, "group", c.Group)
	set(content, "client", c.Client)
	set(content, "client_url", c.ClientURL)
	var images, links []object
	for _, image := range c.Images {
		if src := m.text(image.Src); src != "" {
			images = append(images, object{"src": src, "alt": m.text(image.Alt), "href": m.text(image.Href)})
		}
	}
	for _, link := range c.Links {
		if href := m.text(link.Href); href != "" {
			links = append(links, object{"href": href, "text": m.text(link.Text)})
		}
	}
	if len(images) > 0 {
		content["images"] = images
	}
	if len(links) > 0 {
		content["links"] = links
	}
	return content, err
}

type opsgenie struct {
	alertmanager.Opsgenie
	poster
}

type opsgenieResponder struct {
	ID       string `json:"id,omitempty"`
	Name     string `json:"name,omitempty"`
	Username string `json:"username,omitempty"`
	Type     string `json:"type"`
}

type opsgenieAlert struct {
	Alias       string              `json:"alias"`
	Message     string              `json:"message"`
	Description string              `json:"description,omitempty"`
	Details     map[string]string   `json:"details"`
	Source      string              `json:"source"`
	Responders  []opsgenieResponder `json:"responders,omitempty"`
	Tags        []string            `json:"tags,omitempty"`
	Note        string              `json:"note,omitempty"`
	Priority    string              `json:"priority,omitempty"`
	Entity      string              `json:"entity,omitempty"`
	Actions     []string            `json:"actions,omitempty"`
}

func (c opsgenie) prepare(m *message) (attempt, error) {
	key, err := m.secret(c.APIKey, c.APIKeyFile)
	if err != nil {
		return nil, err
	}
	send := func(method, path string, body any) (attempt, error) {
		u := under(c.APIURL, "v2/alerts"+path)
		if path != "" {
			query := u.Query()
			query.Set("identifierType", "alias")
			u.RawQuery = query.Encode()
		}
		return c.request(request{method: method, address: u.String(), headers: map[string]string{"Authorization": "GenieKey " + key}, body: body})
	}
	id := m.groupID()
	if !m.firing() {
		return send(http.MethodPost, "/"+id+"/close", object{"source": m.text(c.Source)})
	}
	content := c.alert(m)
	create, err := send(http.MethodPost, "", content)
	if err != nil || !c.UpdateAlerts {
		return create, err
	}
	// Opsgenie keeps the texts of an alert that is already open.
	message, err := send(http.MethodPut, "/"+id+"/message", object{"message": content.Message})
	if err != nil {
		return nil, err
	}
	description, err := send(http.MethodPut, "/"+id+"/description", object{"description": content.Description})
	if err != nil {
		return nil, err
	}
	return inOrder(create, message, description), nil
}

func (c opsgenie) alert(m *message) opsgenieAlert {
	details := maps.Clone(map[string]string(m.data.CommonLabels))
	if details == nil {
		details = map[string]string{}
	}
	maps.Copy(details, m.texts(c.Details))
	content := opsgenieAlert{
		// https://docs.opsgenie.com/docs/alert-api#create-alert
		Alias: m.groupID(), Message: m.shorten("message", m.text(c.Message), 130), Description: m.shorten("description", m.text(c.Description), 15000),
		Details: details, Source: m.text(c.Source), Tags: split(m.text(c.Tags)), Note: m.text(c.Note), Priority: m.text(c.Priority),
		Entity: m.text(c.Entity), Actions: split(m.text(c.Actions)),
	}
	for _, r := range c.Responders {
		one := opsgenieResponder{m.text(r.ID), m.text(r.Name), m.text(r.Username), m.text(r.Type)}
		switch {
		case one.ID == "" && one.Name == "" && one.Username == "":
			// The labels of these alerts do not give any.
		case one.Type == "teams":
			for _, team := range split(one.Name) {
				content.Responders = append(content.Responders, opsgenieResponder{Name: team, Type: "team"})
			}
		default:
			content.Responders = append(content.Responders, one)
		}
	}
	return content
}

// split returns the parts of a list separated by commas.
func split(text string) []string {
	var parts []string
	for part := range strings.SplitSeq(text, ",") {
		if part = strings.TrimSpace(part); part != "" {
			parts = append(parts, part)
		}
	}
	return parts
}

type victorOps struct {
	alertmanager.VictorOps
	poster
}

func (c victorOps) prepare(m *message) (attempt, error) {
	key, err := secret(c.APIKey, c.APIKeyFile)
	if err != nil {
		return nil, err
	}
	kind := m.text(c.MessageType)
	switch {
	case !m.firing():
		kind = "RECOVERY"
	case !slices.Contains([]string{"INFO", "WARNING", "CRITICAL"}, kind):
		kind = "CRITICAL"
	}
	content := m.texts(c.CustomFields)
	maps.Copy(content, map[string]string{
		"message_type": kind, "entity_id": m.groupID(), "entity_display_name": m.text(c.EntityDisplayName),
		"state_message": m.shorten("state_message", m.text(c.StateMessage), 20480), "monitoring_tool": m.text(c.MonitoringTool),
	})
	return c.request(request{address: under(c.APIURL, key+"/"+m.text(c.RoutingKey)).String(), body: content})
}
