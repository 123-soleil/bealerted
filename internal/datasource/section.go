package datasource

import (
	"fmt"
	"slices"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/bealerted/bealerted/internal/document"
	"github.com/bealerted/bealerted/internal/httpclient"
)

const sectionTimeout = 10 * time.Second

// Section reads the data sources of a program around bealerted, which only asks for metrics.
// Relative paths start from the directory.
func Section(p *document.Parser, directory string, n *yaml.Node) []Config {
	var all []Config
	names := map[string]bool{}
	for _, item := range p.Items(n, "datasources") {
		one := metrics(p, directory, item)
		if one.Name != "" && names[one.Name] {
			p.Errorf(item, "data source %q is defined twice", one.Name)
		}
		names[one.Name] = true
		all = append(all, one)
	}
	return all
}

func metrics(p *document.Parser, directory string, n *yaml.Node) Config {
	if name := p.Peek(n, "name"); name != "" {
		p.Context = fmt.Sprintf("data source %q", name)
	}
	defer func() { p.Context = "" }()
	var d Config
	var kind string
	found := httpclient.Read(p, directory, n, "data source", &d.Config, sectionTimeout, "", map[string]any{"name": &d.Name, "type": &kind})
	if m := document.Resolve(n); m == nil || m.Kind != yaml.MappingNode {
		return d
	}
	p.Required(n, found, "name", d.Name)
	if found["url"] == nil {
		p.Errorf(n, "url is required")
	}
	if p.Required(n, found, "type", kind) {
		if d.Type = Type(kind); d.Type != VictoriaMetrics && d.Type != Prometheus {
			p.Errorf(found["type"], "unknown type %q, want %s or %s", kind, VictoriaMetrics, Prometheus)
		}
	}
	return d
}

// Choose checks the name of a data source written at a node, or takes the only one. Parent is
// what needs it.
func Choose(p *document.Parser, all []Config, parent, at *yaml.Node, name *string) {
	switch {
	case *name == "" && len(all) == 1:
		*name = all[0].Name
	case *name == "":
		p.Errorf(parent, "datasource is required, as the configuration has %d data sources", len(all))
	case !slices.ContainsFunc(all, func(d Config) bool { return d.Name == *name }):
		p.Errorf(at, "unknown data source %q", *name)
	}
}
