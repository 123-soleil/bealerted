package config

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/prometheus/alertmanager/pkg/labels"
	"github.com/prometheus/common/model"
	"go.yaml.in/yaml/v3"

	"github.com/bealerted/bealerted/internal/alertmanager"
	"github.com/bealerted/bealerted/internal/digest"
	"github.com/bealerted/bealerted/internal/document"
)

// CheckDigests reports the problems of the digests with the notifications. The retention is the
// one of the history, or zero without history.
func (c *Config) CheckDigests(routing *alertmanager.Config, retention time.Duration) error {
	if c == nil || !c.Enabled(Digests) {
		return nil
	}
	if !c.Enabled(History) {
		retention = 0
	}
	return digest.Check(c.Digests, routing, retention)
}

func (p *parser) digests(n *yaml.Node) {
	names := map[string]bool{}
	for i, item := range p.Items(n, "digests") {
		p.Context = fmt.Sprintf("digests[%d]", i)
		if name := p.Peek(item, "name"); name != "" {
			p.Context = fmt.Sprintf("digest %q", name)
		}
		r := p.digest(item)
		if r.Name != "" && names[r.Name] {
			p.Errorf(item, "the name is used twice")
		}
		names[r.Name] = true
		p.result.Digests = append(p.result.Digests, r)
	}
	p.Context = ""
}

func (p *parser) digest(n *yaml.Node) digest.Digest {
	r := digest.Digest{
		SendEmpty: true, GroupBy: []string{model.AlertNameLabel}, Title: digest.DefaultTitle,
		Position: document.Error{File: p.name, Line: n.Line, Column: n.Column, Context: p.Context},
	}
	var (
		schedule, timezone string
		period             document.Duration
		filters            *yaml.Node
	)
	found := p.Fields(n, "digests", map[string]any{
		"name": &r.Name, "schedule": &schedule, "timezone": &timezone, "receiver": &r.Receiver, "period": &period,
		"matchers": &filters, "group_by": &r.GroupBy, "send_empty": &r.SendEmpty, "title": &r.Title, "text": &r.Text, "html": &r.HTML,
	})
	if found == nil {
		return r
	}
	p.required(n, found, "name", r.Name)
	p.required(n, found, "receiver", r.Receiver)
	location := time.Local
	if timezone != "" {
		var err error
		if location, err = time.LoadLocation(timezone); err != nil {
			p.Errorf(found["timezone"], "unknown timezone %q, want a name such as Europe/Paris", timezone)
			location = time.UTC
		}
	}
	if p.required(n, found, "schedule", schedule) {
		var err error
		if r.Schedule, err = digest.ParseSchedule(schedule, location); err != nil {
			p.Errorf(found["schedule"], "invalid schedule: %w", err)
		}
	}
	if r.Period = time.Duration(period); found["period"] == nil {
		p.Errorf(n, "period is required, such as 24h or 7d")
	} else if r.Period < time.Minute {
		p.Errorf(found["period"], "period must be at least 1m")
	}
	for _, item := range p.Items(filters, "matchers") {
		var text string
		if err := item.Decode(&text); err != nil {
			p.FieldError(item, "matchers", err)
			continue
		}
		list, err := alertmanager.ParseMatchers(text)
		if err != nil || len(list) == 0 {
			p.Errorf(item, "invalid matcher, want a text such as severity=\"page\"")
			continue
		}
		r.Matchers = append(r.Matchers, []*labels.Matcher(list)...)
	}
	if len(r.GroupBy) == 0 || slices.Contains(r.GroupBy, "") {
		p.Errorf(found["group_by"], "group_by must have names of labels")
	}
	// The default HTML would hide a text of the user.
	if strings.TrimSpace(r.Text) == "" {
		r.Text = digest.DefaultText
		if r.HTML == "" {
			r.HTML = digest.DefaultHTML
		}
	}
	return r
}
