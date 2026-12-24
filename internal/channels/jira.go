package channels

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bealerted/bealerted/internal/alertmanager"
)

// jira keeps an issue for each group of alerts. A label of the issue identifies the
// group.
type jira struct {
	alertmanager.Jira
	poster
}

type jiraIssue struct {
	Key    string
	Fields struct {
		Status *struct {
			StatusCategory struct{ Key string }
		}
	}
}

func (i jiraIssue) done() bool { return i.Fields.Status.StatusCategory.Key == "done" }

func (c jira) prepare(m *message) (attempt, error) {
	project := m.text(c.Project)
	label := "ALERT{" + m.groupID() + "}"
	fields, err := c.fields(m, project, label)
	if err != nil {
		return nil, err
	}
	update := maps.Clone(fields)
	for name, text := range map[string]alertmanager.JiraText{"summary": c.Summary, "description": c.Description} {
		if _, own := c.Fields[name]; !own && text.EnableUpdate != nil && !*text.EnableUpdate {
			delete(update, name)
		}
	}
	firing, query := m.firing(), c.query(m.firing(), project, label)
	return func(ctx context.Context) error {
		// A new attempt searches again: the previous one may have created the issue.
		issue, err := c.search(ctx, m, query)
		switch {
		case err != nil:
			return fmt.Errorf("search of the issue: %w", err)
		case issue == nil && !firing:
			return nil // There is nothing to close.
		case issue == nil:
			if err := c.do(ctx, request{address: c.address("issue"), body: object{"fields": fields}}); err != nil {
				return fmt.Errorf("creation of the issue: %w", err)
			}
			return nil
		}
		if err := c.do(ctx, request{method: http.MethodPut, address: c.address("issue", issue.Key), body: object{"fields": update}}); err != nil {
			return fmt.Errorf("update of the issue %s: %w", issue.Key, err)
		}
		return c.move(ctx, issue, firing)
	}, nil
}

func (c jira) address(path ...string) string { return c.APIURL.JoinPath(path...).String() }

// do sends a request at once.
func (c jira) do(ctx context.Context, r request) error {
	r.headers = map[string]string{"Accept-Language": "en"}
	send, err := c.request(r)
	if err != nil {
		return permanent(err)
	}
	return send(ctx)
}

// read decodes the answer of Jira.
func (c jira) read(ctx context.Context, r request, answer any) error {
	r.accept = func(r reply) error {
		if err := json.Unmarshal(r.body, answer); err != nil {
			return errors.New("the answer is not the one of Jira")
		}
		return nil
	}
	return c.do(ctx, r)
}

// The limits of https://support.atlassian.com/jira-software-cloud/docs/what-is-the-issue-view/.
const (
	maxJiraSummary     = 255
	maxJiraDescription = 32767
)

func (c jira) fields(m *message, project, label string) (object, error) {
	labels := []string{label}
	for _, text := range c.Labels {
		labels = append(labels, m.text(text))
	}
	slices.Sort(labels)
	fields := object{
		"project": object{"key": project}, "issuetype": object{"name": m.text(c.IssueType)}, "labels": labels,
		"summary": m.shorten("summary", m.text(c.Summary.Template), maxJiraSummary),
	}
	description := m.shorten("description", m.text(c.Description.Template), maxJiraDescription)
	switch {
	case strings.TrimSpace(description) == "":
	case strings.HasSuffix(strings.TrimRight(c.APIURL.Path, "/"), "/3"):
		if !json.Valid([]byte(description)) && m.err == nil {
			return nil, errors.New("the version 3 of the API of Jira wants a description in JSON (Atlassian Document Format): change the description, or use the version 2")
		}
		fields["description"] = json.RawMessage(description)
	default:
		fields["description"] = description
	}
	if priority := m.text(c.Priority); priority != "" {
		fields["priority"] = object{"name": priority}
	}
	for name, value := range c.Fields {
		var err error
		if fields[name], err = m.value(value); err != nil {
			return nil, fmt.Errorf("invalid fields: %w", err)
		}
	}
	return fields, nil
}

// query returns the search of the issue of the group, in JQL. If alerts are active, it
// may be a closed issue to reopen.
func (c jira) query(firing bool, project, label string) string {
	var b strings.Builder
	if c.WontFixResolution != "" {
		// Without the first part, the open issues would not match.
		fmt.Fprintf(&b, "(resolution is EMPTY or resolution != %q) and ", c.WontFixResolution)
	}
	if minutes := int64(time.Duration(c.ReopenDuration).Minutes()); firing && c.ReopenTransition != "" && minutes > 0 {
		fmt.Fprintf(&b, "(resolutiondate is EMPTY OR resolutiondate >= -%dm) and ", minutes)
	} else {
		b.WriteString("statusCategory != Done and ")
	}
	fmt.Fprintf(&b, "project=%q and labels=%q order by status ASC,resolutiondate DESC", project, label)
	return b.String()
}

// search returns nil if there is no issue.
func (c jira) search(ctx context.Context, m *message, query string) (*jiraIssue, error) {
	to := c.address("search")
	if c.APIType == "cloud" || c.APIType == "auto" && strings.HasSuffix(c.APIURL.Host, "atlassian.net") {
		// Jira Cloud only has this search in the version 3.
		to = strings.Replace(c.address("search", "jql"), "/rest/api/2/", "/rest/api/3/", 1)
	}
	var found struct{ Issues []jiraIssue }
	if err := c.read(ctx, request{address: to, body: object{"jql": query, "maxResults": 2, "fields": []string{"status"}}}, &found); err != nil {
		return nil, err
	}
	if len(found.Issues) == 0 {
		return nil, nil
	}
	if len(found.Issues) > 1 {
		m.log.Warn("several issues for the same group of alerts, only the first one is used", "issue", found.Issues[0].Key)
	}
	return &found.Issues[0], nil
}

// move closes or reopens an issue, if its state is not the one of the alerts.
func (c jira) move(ctx context.Context, issue *jiraIssue, firing bool) error {
	name := c.ResolveTransition
	if firing {
		name = c.ReopenTransition
	}
	if name == "" || issue.Fields.Status == nil || issue.done() != firing {
		return nil
	}
	to := c.address("issue", issue.Key, "transitions")
	var available struct{ Transitions []struct{ ID, Name string } }
	if err := c.read(ctx, request{method: http.MethodGet, address: to}, &available); err != nil {
		return fmt.Errorf("transitions of the issue %s: %w", issue.Key, err)
	}
	for _, transition := range available.Transitions {
		if transition.Name == name {
			if err := c.do(ctx, request{address: to, body: object{"transition": object{"id": transition.ID}}}); err != nil {
				return fmt.Errorf("transition %q of the issue %s: %w", name, issue.Key, err)
			}
			return nil
		}
	}
	return permanent(fmt.Errorf("the issue %s has no transition %q", issue.Key, name))
}
