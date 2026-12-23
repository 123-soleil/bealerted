package rules

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/VictoriaMetrics/metricsql"
	"go.yaml.in/yaml/v3"
)

// duration is a duration in the format of Prometheus and vmalert: 5m, 1h30m,
// 1.5h, or a number of seconds.
type duration time.Duration

func (d *duration) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.ScalarNode {
		return errors.New("a duration such as 30s or 5m is expected")
	}
	// The "i" unit is relative to the step of a query, which rules do not have.
	if strings.ContainsAny(n.Value, "iI") {
		return fmt.Errorf("invalid duration %q", n.Value)
	}
	ms, err := metricsql.DurationValue(n.Value, 0)
	if err != nil {
		return fmt.Errorf("invalid duration %q", n.Value)
	}
	const limit = math.MaxInt64 / int64(time.Millisecond)
	if ms > limit || ms < -limit {
		return fmt.Errorf("duration %q is too long", n.Value)
	}
	*d = duration(time.Duration(ms) * time.Millisecond)
	return nil
}

func (p *parser) parseGroup(n *yaml.Node) Group {
	var (
		g                                         Group
		kind                                      string
		interval                                  duration
		evalOffset, evalDelay, queryOffset        *duration
		labels, headers, notifierHeaders, ruleSet *yaml.Node
	)
	defer func() { p.group = "" }()
	// Read the name first: every error of the group mentions it.
	p.group = p.peek(n, "name")
	found := p.fields(n, "group", map[string]any{
		"name":             &g.Name,
		"type":             &kind,
		"interval":         &interval,
		"eval_offset":      &evalOffset,
		"eval_delay":       &evalDelay,
		"query_offset":     &queryOffset,
		"eval_alignment":   &g.EvalAlignment,
		"limit":            &g.Limit,
		"concurrency":      &g.Concurrency,
		"labels":           &labels,
		"params":           &g.Params,
		"headers":          &headers,
		"notifier_headers": &notifierHeaders,
		"debug":            &g.Debug,
		"rules":            &ruleSet,
	})
	if m := resolve(n); m == nil || m.Kind != yaml.MappingNode {
		return g
	}
	if name := resolve(found["name"]); isNull(name) {
		p.errorf(resolve(n), "the group has no name")
	} else if name.Kind == yaml.ScalarNode && name.Value == "" {
		p.errorf(name, "the name of the group is empty")
	}
	switch kind {
	case "", "prometheus":
	case "graphite", "vlogs":
		p.errorf(found["type"], "the group type %q is not supported yet, only prometheus is", kind)
	default:
		p.errorf(found["type"], "unknown group type %q, only prometheus is supported", kind)
	}

	g.Interval = time.Duration(interval)
	g.EvalOffset = (*time.Duration)(evalOffset)
	g.EvalDelay = (*time.Duration)(evalDelay)
	p.notNegative(found["interval"], "interval", interval < 0)
	p.notNegative(found["limit"], "limit", g.Limit != nil && *g.Limit < 0)
	p.notNegative(found["concurrency"], "concurrency", g.Concurrency < 0)
	p.notNegative(found["query_offset"], "query_offset", queryOffset != nil && *queryOffset < 0)
	if evalOffset != nil && max(*evalOffset, -*evalOffset) > interval {
		p.errorf(found["eval_offset"], "eval_offset must not be greater than the interval of the group")
	}
	if evalOffset != nil && evalDelay != nil {
		p.errorf(found["eval_delay"], "eval_delay cannot be used with eval_offset")
	}
	if queryOffset != nil {
		if evalOffset != nil || evalDelay != nil {
			p.errorf(found["query_offset"], "query_offset cannot be used with eval_offset or eval_delay")
		}
		g.EvalDelay = (*time.Duration)(queryOffset)
	}

	g.Labels = p.names(labels, "label")
	g.Headers = p.headers(headers, "headers")
	g.NotifierHeaders = p.headers(notifierHeaders, "notifier_headers")

	seen := map[string]bool{}
	for _, item := range p.items(ruleSet, "rules") {
		rule := p.parseRule(item, kind == "" || kind == "prometheus")
		id := identity(&rule)
		if rule.Name() != "" && seen[id] {
			p.rule = rule.Name()
			p.errorf(item, "the rule is defined twice in the group, with the same expression and labels")
			p.rule = ""
		}
		seen[id] = true
		g.Rules = append(g.Rules, rule)
	}
	return g
}

var metricTypes = []string{
	"counter", "gauge", "histogram", "gaugehistogram", "summary", "info", "stateset", "unknown",
}

// parseRule reads a rule. The expression is only checked if it is PromQL or
// MetricsQL.
func (p *parser) parseRule(n *yaml.Node, checkExpr bool) Rule {
	var (
		r                             Rule
		wait, keep                    duration
		labels, annotations, metadata *yaml.Node
	)
	defer func() { p.rule = "" }()
	if p.rule = p.peek(n, "alert"); p.rule == "" {
		p.rule = p.peek(n, "record")
	}
	before := len(p.errs)
	found := p.fields(n, "rule", map[string]any{
		"alert":                &r.Alert,
		"record":               &r.Record,
		"expr":                 &r.Expr,
		"for":                  &wait,
		"keep_firing_for":      &keep,
		"labels":               &labels,
		"annotations":          &annotations,
		"metadata":             &metadata,
		"debug":                &r.Debug,
		"update_entries_limit": &r.UpdateEntriesLimit,
	})
	invalid := len(p.errs) > before
	n = resolve(n)
	if n == nil || n.Kind != yaml.MappingNode {
		return r
	}
	r.For, r.KeepFiringFor = time.Duration(wait), time.Duration(keep)

	switch {
	case r.Alert != "" && r.Record != "":
		p.errorf(n, "a rule cannot have both alert and record")
	case r.Alert == "" && r.Record == "" && !invalid:
		p.errorf(n, "a rule must have either alert or record")
	case r.Record != "":
		for _, name := range []string{"for", "keep_firing_for", "annotations"} {
			if !isNull(found[name]) {
				p.errorf(found[name], "%s is not allowed in a recording rule", name)
			}
		}
		if !utf8.ValidString(r.Record) || strings.ContainsAny(r.Record, "{}") {
			p.errorf(found["record"], "invalid metric name %q", r.Record)
		}
	}
	p.notNegative(found["for"], "for", wait < 0)
	p.notNegative(found["keep_firing_for"], "keep_firing_for", keep < 0)

	if strings.TrimSpace(r.Expr) == "" {
		if !invalid {
			p.errorf(n, "the rule has no expr")
		}
	} else if checkExpr {
		if _, err := metricsql.Parse(r.Expr); err != nil {
			p.errorf(found["expr"], "invalid expr: %w", err)
		}
	}

	r.Labels = p.names(labels, "label")
	r.Annotations = p.names(annotations, "annotation")
	if !isNull(metadata) {
		if r.Alert != "" {
			p.errorf(metadata, "metadata is not allowed in an alerting rule")
		}
		meta := p.fields(metadata, "metadata", map[string]any{
			"help": &r.Metadata.Help,
			"type": &r.Metadata.Type,
			"unit": &r.Metadata.Unit,
		})
		if r.Metadata.Type != "" && !slices.Contains(metricTypes, r.Metadata.Type) {
			p.errorf(meta["type"], "unknown metric type %q", r.Metadata.Type)
		}
	}
	return r
}

// peek returns a text field of a mapping, or an empty string.
func (p *parser) peek(n *yaml.Node, name string) string {
	n = resolve(n)
	if n == nil || n.Kind != yaml.MappingNode {
		return ""
	}
	found := map[string]*yaml.Node{}
	p.collect(n, found)
	if value := resolve(found[name]); !isNull(value) && value.Kind == yaml.ScalarNode {
		return value.Value
	}
	return ""
}

func (p *parser) notNegative(n *yaml.Node, name string, negative bool) {
	if negative {
		p.errorf(n, "%s must not be negative", name)
	}
}

// names decodes labels or annotations and checks their names. Like Prometheus
// 3, it accepts any UTF-8 name.
func (p *parser) names(n *yaml.Node, what string) map[string]string {
	if isNull(n) {
		return nil
	}
	var values map[string]string
	if err := n.Decode(&values); err != nil {
		p.fieldError(n, what+"s", err)
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(values)) {
		if name == "" || !utf8.ValidString(name) || what == "label" && name == "__name__" {
			p.errorf(n, "invalid %s name %q", what, name)
		}
	}
	return values
}

// headers decodes HTTP headers written as "Name: value". Errors do not show
// them, as they may hold a secret.
func (p *parser) headers(n *yaml.Node, what string) []Header {
	var headers []Header
	for _, item := range p.items(n, what) {
		var text string
		if err := item.Decode(&text); err != nil {
			p.fieldError(item, what, err)
			continue
		}
		name, value, ok := strings.Cut(text, ":")
		name = strings.TrimSpace(name)
		if !ok || name == "" {
			p.errorf(item, "invalid header in %s, \"Name: value\" is expected", what)
			continue
		}
		headers = append(headers, Header{Name: name, Value: strings.TrimSpace(value)})
	}
	return headers
}

// identity returns what makes a rule unique in its group.
func identity(r *Rule) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%q %q %q", r.Alert, r.Record, r.Expr)
	for _, name := range slices.Sorted(maps.Keys(r.Labels)) {
		fmt.Fprintf(&b, " %q=%q", name, r.Labels[name])
	}
	return b.String()
}
