package alertmanager

import (
	htmltemplate "html/template"
	"path/filepath"
	"strings"
	"text/template"
	"text/template/parse"

	amtemplate "github.com/prometheus/alertmanager/template"
	"go.yaml.in/yaml/v3"

	"github.com/bealerted/bealerted/internal/document"
)

// templates checks the texts of the notifications.
type templates struct {
	// root has the default templates and those of the files. It is nil if they
	// cannot be read.
	root *template.Template
}

func (t *templates) load(p *parser, n *yaml.Node) {
	var root *template.Template
	capture := func(text *template.Template, _ *htmltemplate.Template) { root = text }
	valid := true
	for i, item := range p.Items(n, "templates") {
		if i >= len(p.result.Templates) {
			return // The list is invalid.
		}
		if _, err := filepath.Match(p.result.Templates[i], ""); err != nil {
			p.Errorf(item, "invalid pattern in templates")
			valid = false
			continue
		}
		if _, err := amtemplate.FromGlobs(p.result.Templates[i : i+1]); err != nil {
			p.Errorf(item, "invalid template file: %w", err)
			valid = false
		}
	}
	if !valid {
		return
	}
	if _, err := amtemplate.FromGlobs(p.result.Templates, capture); err != nil {
		p.Errorf(n, "invalid template files: %w", err)
		return
	}
	t.root = root
	for _, defined := range root.Templates() {
		if name := t.missing(defined); name != "" {
			p.Errorf(n, "template %q uses the template %q, which is not defined", defined.Name(), name)
		}
	}
}

// check reports the problem of a text written as a template. Without it, the
// notification would fail.
func (t *templates) check(p *parser, n *yaml.Node, what string) {
	if text, err := t.parse(n); err != nil {
		p.Errorf(n, "invalid template in %s: %w", what, err)
	} else if text != nil {
		if name := t.missing(text); name != "" {
			p.Errorf(n, "%s uses the template %q, which is not defined", what, name)
		}
	}
}

// checkSecret is like check, but does not show the text.
func (t *templates) checkSecret(p *parser, n *yaml.Node, what string) {
	if text, err := t.parse(n); err != nil || text != nil && t.missing(text) != "" {
		p.Errorf(n, "invalid template in %s", what)
	}
}

func (t *templates) parse(n *yaml.Node) (*template.Template, error) {
	n = document.Resolve(n)
	if t.root == nil || document.IsNull(n) || n.Kind != yaml.ScalarNode || !strings.Contains(n.Value, "{{") {
		return nil, nil
	}
	root, err := t.root.Clone()
	if err != nil {
		return nil, err
	}
	return root.New("").Parse(n.Value)
}

// missing returns the name of a template that is used but not defined.
func (t *templates) missing(text *template.Template) string {
	if text.Tree == nil {
		return ""
	}
	return missing(text, text.Root)
}

func missing(t *template.Template, n parse.Node) string {
	branch := func(b *parse.BranchNode) string {
		if name := missing(t, b.List); name != "" || b.ElseList == nil {
			return name
		}
		return missing(t, b.ElseList)
	}
	switch n := n.(type) {
	case *parse.ListNode:
		for _, child := range n.Nodes {
			if name := missing(t, child); name != "" {
				return name
			}
		}
	case *parse.IfNode:
		return branch(&n.BranchNode)
	case *parse.RangeNode:
		return branch(&n.BranchNode)
	case *parse.WithNode:
		return branch(&n.BranchNode)
	case *parse.TemplateNode:
		if t.Lookup(n.Name) == nil {
			return n.Name
		}
	}
	return ""
}
