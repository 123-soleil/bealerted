package action

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/bealerted/bealerted/internal/datasource"
	"github.com/bealerted/bealerted/internal/watch"
)

// States of a condition. The conditions of an action together have one of them too.
const (
	Met    = "met"
	Unmet  = "unmet"
	Unsure = "unknown"
)

// The names of the alerts of ba-action, which never start an action.
const (
	alertName    = "ActionFailed"
	approvalName = "ActionToApprove"
)

// maxNames limits what a text names.
const maxNames = 5

// ConditionStatus is a condition for the page.
type ConditionStatus struct {
	// Kind is alert or query.
	Kind string `json:"kind"`
	Text string `json:"text"`
	// State is met, unmet or unknown.
	State string `json:"state"`
	// Detail tells what was found, or why nobody knows.
	Detail string `json:"detail,omitempty"`
}

func (c *Condition) status() ConditionStatus {
	if c.Query != "" {
		return ConditionStatus{Kind: "query", Text: c.Query, State: Unsure}
	}
	texts := make([]string, len(c.Matchers))
	for i, m := range c.Matchers {
		texts[i] = m.String()
	}
	return ConditionStatus{Kind: "alert", Text: strings.Join(texts, ", "), State: Unsure}
}

// evaluate looks at all the conditions, and adds what it finds to the input.
func (a *Action) evaluate(ctx context.Context, state watch.State, sources map[string]*datasource.Client, interval time.Duration) (all []ConditionStatus, together string, in input) {
	in = input{Action: a.Name, Time: time.Now().UTC(), Alerts: []inputAlert{}, Queries: []inputQuery{}}
	together = Met
	for i := range a.When {
		c := &a.When[i]
		one := c.status()
		if c.Query != "" {
			c.ask(ctx, &one, &in, sources[c.Datasource], interval)
		} else {
			c.look(&one, &in, state)
		}
		all = append(all, one)
		// One that is not met is enough to know that they are not all met.
		if one.State == Unmet || one.State == Unsure && together == Met {
			together = one.State
		}
	}
	return all, together, in
}

// look finds the alerts that match. Those of a server that does not answer do not count: nobody
// knows whether they still fire.
func (c *Condition) look(one *ConditionStatus, in *input, state watch.State) {
	var names []string
	for _, alert := range state.Alerts {
		if alert.Outdated || alert.Labels["alertname"] == alertName || alert.Labels["alertname"] == approvalName || !c.Muted && alert.State != "firing" || !alert.Matches(c.Matchers) {
			continue
		}
		name := alert.Labels["alertname"]
		if instance := alert.Labels["instance"]; instance != "" {
			name += " (" + instance + ")"
		}
		names = append(names, watch.OneLine(name))
		in.Alerts = append(in.Alerts, inputAlert{alert.Labels, alert.Annotations, alert.StartsAt})
	}
	if len(names) > 0 {
		one.State, one.Detail = Met, some(names)
		return
	}
	var silent []string
	for _, server := range state.Servers {
		if server.State != "up" {
			silent = append(silent, server.Name)
		}
	}
	if len(state.Servers) == 0 || len(silent) > 0 {
		one.Detail = "no answer from " + some(silent)
		return
	}
	one.State = Unmet
}

// ask sends the query. As in a rule, each series that it finds counts, whatever its value.
func (c *Condition) ask(ctx context.Context, one *ConditionStatus, in *input, client *datasource.Client, interval time.Duration) {
	result, err := client.Query(ctx, datasource.Query{Expr: c.Query, Time: time.Now(), Interval: interval})
	switch {
	case err != nil:
		one.Detail = watch.OneLine(err.Error())
		return
	case result.Partial:
		one.Detail = "the answer of the data source is partial"
		return
	case len(result.Samples) == 0:
		one.State = Unmet
		return
	}
	asked := inputQuery{Query: c.Query}
	var values []string
	for _, sample := range result.Samples {
		value := strconv.FormatFloat(sample.Value, 'g', -1, 64)
		asked.Series = append(asked.Series, inputSeries{sample.Labels, value})
		if instance := sample.Labels["instance"]; instance != "" {
			value += " (" + instance + ")"
		}
		values = append(values, watch.OneLine(value))
	}
	in.Queries = append(in.Queries, asked)
	one.State, one.Detail = Met, some(values)
}

// some writes the first texts of a list.
func some(texts []string) string {
	text := strings.Join(texts[:min(len(texts), maxNames)], ", ")
	if more := len(texts) - maxNames; more > 0 {
		text += fmt.Sprintf(" and %d more", more)
	}
	return text
}
