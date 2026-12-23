// Package template expands the templates of labels and annotations, with the
// variables and functions of both Prometheus and vmalert.
package template

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	texttemplate "text/template"
	"text/template/parse"
	"time"

	"github.com/bealerted/bealerted/internal/datasource"
)

// Template is a parsed template. It can be used concurrently.
type Template struct {
	text string
	// parsed is nil if the text has nothing to expand.
	parsed *texttemplate.Template
}

// External describes this instance of bealerted.
type External struct {
	URL    string
	Path   string
	Labels map[string]string
}

// Env is what the functions of a template depend on.
type Env struct {
	// Query implements the query function.
	Query QueryFunc
	// Now is the time of the evaluation.
	Now      time.Time
	External External
}

// QueryFunc evaluates an expression in the language of the rule.
type QueryFunc func(ctx context.Context, expr string) ([]datasource.Sample, error)

// LabelData is available in the templates of labels. It has nothing that changes
// during the life of an alert, except its value, as an alert is identified by its
// labels.
type LabelData struct {
	Labels map[string]string
	Value  float64
	Expr   string
}

// AnnotationData is available in the templates of annotations.
type AnnotationData struct {
	Labels map[string]string
	Value  float64
	Expr   string
	// Type is the type of the group: prometheus or vlogs.
	Type      string
	ActiveAt  time.Time
	For       time.Duration
	IsPartial bool
}

// The fields of External are promoted next to those of the data.
type (
	external struct {
		ExternalLabels map[string]string
		ExternalURL    string
	}
	labelFields struct {
		LabelData
		external
	}
	annotationFields struct {
		AnnotationData
		external
	}
)

const (
	labelVariables = `{{$labels := .Labels}}{{$value := .Value}}{{$expr := .Expr}}` +
		`{{$externalLabels := .ExternalLabels}}{{$externalURL := .ExternalURL}}`
	annotationVariables = labelVariables +
		`{{$type := .Type}}{{$activeAt := .ActiveAt}}{{$for := .For}}{{$isPartial := .IsPartial}}`
)

// ParseLabel parses the value of a label.
func ParseLabel(text string) (*Template, error) { return parseText(labelVariables, text) }

// ParseAnnotation parses the value of an annotation.
func ParseAnnotation(text string) (*Template, error) { return parseText(annotationVariables, text) }

func parseText(variables, text string) (*Template, error) {
	t := &Template{text: text}
	if !strings.Contains(text, "{{") {
		return t, nil
	}
	parsed, err := texttemplate.New("text").Option("missingkey=zero").
		Funcs(functions(context.Background(), Env{})).Parse(variables + text)
	if err != nil {
		return nil, &Error{err}
	}
	for _, defined := range parsed.Templates() {
		if name := undefined(parsed, defined.Root); name != "" {
			return nil, fmt.Errorf("template %q is not defined, template files are not supported yet", name)
		}
	}
	t.parsed = parsed
	return t, nil
}

// undefined returns the name of a template that is called but does not exist.
func undefined(t *texttemplate.Template, list *parse.ListNode) string {
	if list == nil {
		return ""
	}
	for _, node := range list.Nodes {
		var branch *parse.BranchNode
		switch n := node.(type) {
		case *parse.TemplateNode:
			if t.Lookup(n.Name) == nil {
				return n.Name
			}
			continue
		case *parse.IfNode:
			branch = &n.BranchNode
		case *parse.RangeNode:
			branch = &n.BranchNode
		case *parse.WithNode:
			branch = &n.BranchNode
		default:
			continue
		}
		for _, list := range []*parse.ListNode{branch.List, branch.ElseList} {
			if name := undefined(t, list); name != "" {
				return name
			}
		}
	}
	return ""
}

// ExpandLabel expands a template returned by ParseLabel. The error wraps a
// *QueryError if a query failed.
func (t *Template) ExpandLabel(ctx context.Context, env Env, data LabelData) (string, error) {
	return t.expand(ctx, env, labelFields{data, external{env.External.Labels, env.External.URL}})
}

// ExpandAnnotation expands a template returned by ParseAnnotation. The error
// wraps a *QueryError if a query failed.
func (t *Template) ExpandAnnotation(ctx context.Context, env Env, data AnnotationData) (string, error) {
	return t.expand(ctx, env, annotationFields{data, external{env.External.Labels, env.External.URL}})
}

func (t *Template) expand(ctx context.Context, env Env, data any) (string, error) {
	if t.parsed == nil {
		return t.text, nil
	}
	// The functions depend on the evaluation.
	bound, err := t.parsed.Clone()
	if err != nil {
		return "", err
	}
	var b strings.Builder
	if err := bound.Option("missingkey=zero").Funcs(functions(ctx, env)).Execute(&b, data); err != nil {
		return "", &Error{err}
	}
	return b.String(), nil
}

// Error is an error in a template.
type Error struct{ err error }

// The position counts the variables added before the text, so it is wrong.
var errorPrefix = regexp.MustCompile(`^template: text:\d+(:\d+)?: (executing "text" )?`)

// Error describes the problem.
func (e *Error) Error() string { return errorPrefix.ReplaceAllString(e.err.Error(), "") }

// Unwrap returns the underlying error.
func (e *Error) Unwrap() error { return e.err }

// QueryError is a failure of the query function: the result is unknown.
type QueryError struct{ Err error }

// Error describes the failure.
func (e *QueryError) Error() string { return e.Err.Error() }

// Unwrap returns the underlying error.
func (e *QueryError) Unwrap() error { return e.Err }
