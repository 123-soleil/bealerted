package rules

import (
	"go.yaml.in/yaml/v3"

	"github.com/bealerted/bealerted/internal/document"
	"github.com/bealerted/bealerted/internal/template"
)

// Parse reads the rule groups of a file. The name is only used in errors.
//
// Expressions are checked in the language given by the resolver. Without a
// resolver, it depends on the type of the group: LogsQL for vlogs, MetricsQL
// otherwise, as it accepts nearly all of PromQL.
//
// Like vmalert, it accepts several YAML documents and replaces %{NAME} with the
// value of the environment variable NAME, if it exists.
//
// It reports every problem at once, as *Error values joined in a single error.
//
// The templates are those that labels and annotations can call. They may be nil.
func Parse(name string, data []byte, resolve Resolver, templates *template.Set) ([]Group, error) {
	if resolve == nil {
		resolve = resolveByType
	}
	p := &parser{Parser: document.NewParser(name), resolve: resolve, templates: templates, seen: map[string]bool{}}
	p.Read(data, p.document)
	if err := p.Err(); err != nil {
		return nil, err
	}
	return p.groups, nil
}

type parser struct {
	*document.Parser
	resolve   Resolver
	templates *template.Set
	groups    []Group
	seen      map[string]bool
}

func (p *parser) document(root *yaml.Node) {
	var groups *yaml.Node
	p.Fields(root, "rule file", map[string]any{"groups": &groups})
	for _, n := range p.Items(groups, "groups") {
		group := p.parseGroup(n)
		if group.Name != "" && p.seen[group.Name] {
			p.Errorf(n, "group %q is defined twice in the file", group.Name)
		}
		p.seen[group.Name] = true
		p.groups = append(p.groups, group)
	}
}
