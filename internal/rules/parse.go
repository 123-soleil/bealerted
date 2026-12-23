package rules

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Parse reads the rule groups of a file. The name is only used in errors.
//
// Like vmalert, it accepts several YAML documents and replaces %{NAME} with the
// value of the environment variable NAME, if it exists.
//
// It reports every problem at once, as *Error values joined in a single error.
func Parse(name string, data []byte) ([]Group, error) {
	p := &parser{file: name}
	decoder := yaml.NewDecoder(bytes.NewReader(expandEnv(data)))
	for {
		var doc yaml.Node
		err := decoder.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			p.yamlError(nil, err)
			break
		}
		p.document(&doc)
	}
	if len(p.errs) > 0 {
		slices.SortStableFunc(p.errs, func(a, b *Error) int {
			return cmp.Or(cmp.Compare(a.Line, b.Line), cmp.Compare(a.Column, b.Column))
		})
		errs := make([]error, len(p.errs))
		for i, err := range p.errs {
			errs[i] = err
		}
		return nil, errors.Join(errs...)
	}
	return p.groups, nil
}

var envPlaceholder = regexp.MustCompile(`%\{[^{}\s]+\}`)

func expandEnv(data []byte) []byte {
	return envPlaceholder.ReplaceAllFunc(data, func(placeholder []byte) []byte {
		if value, ok := os.LookupEnv(string(placeholder[2 : len(placeholder)-1])); ok {
			return []byte(value)
		}
		return placeholder
	})
}

type parser struct {
	file   string
	group  string
	rule   string
	groups []Group
	errs   []*Error
}

func (p *parser) errorf(n *yaml.Node, format string, args ...any) {
	e := &Error{File: p.file, Group: p.group, Rule: p.rule, Err: fmt.Errorf(format, args...)}
	if n != nil {
		e.Line, e.Column = n.Line, n.Column
	}
	p.errs = append(p.errs, e)
}

var yamlLine = regexp.MustCompile(`^(?:yaml: )?line (\d+): `)

// yamlError reports an error of the YAML library, which gives the line in its
// message. The position of n is used otherwise.
func (p *parser) yamlError(n *yaml.Node, err error) {
	messages := []string{err.Error()}
	var typeError *yaml.TypeError
	if errors.As(err, &typeError) {
		messages = typeError.Errors
	}
	for _, message := range messages {
		at := n
		if m := yamlLine.FindStringSubmatch(message); m != nil {
			message = message[len(m[0]):]
			if line, err := strconv.Atoi(m[1]); err == nil && (n == nil || n.Line != line) {
				at = &yaml.Node{Line: line}
			}
		}
		p.errorf(at, "%s", strings.TrimPrefix(message, "yaml: "))
	}
}

func (p *parser) document(doc *yaml.Node) {
	// Let the library check the whole document first: it refuses duplicate
	// keys, and aliases that are recursive or expand too much.
	var content any
	if err := doc.Decode(&content); err != nil {
		p.yamlError(doc, err)
		return
	}
	if content == nil {
		return
	}
	var groups *yaml.Node
	p.fields(doc.Content[0], "rule file", map[string]any{"groups": &groups})

	names := map[string]bool{}
	for _, g := range p.groups {
		names[g.Name] = true
	}
	for _, n := range p.items(groups, "groups") {
		group := p.parseGroup(n)
		if group.Name != "" && names[group.Name] {
			p.errorf(n, "group %q is defined twice in the file", group.Name)
		}
		names[group.Name] = true
		p.groups = append(p.groups, group)
	}
}

// items returns the elements of a list.
func (p *parser) items(n *yaml.Node, what string) []*yaml.Node {
	n = resolve(n)
	switch {
	case isNull(n):
		return nil
	case n.Kind != yaml.SequenceNode:
		p.errorf(n, "%s must be a list", what)
		return nil
	}
	return n.Content
}

// fields decodes a mapping: each known field into its target, a pointer. A
// target of type **yaml.Node receives the node itself. It returns the nodes of
// the fields found.
func (p *parser) fields(n *yaml.Node, what string, targets map[string]any) map[string]*yaml.Node {
	found := map[string]*yaml.Node{}
	n = resolve(n)
	if isNull(n) || n.Kind != yaml.MappingNode {
		p.errorf(n, "%s must be a mapping", what)
		return found
	}
	p.collect(n, found)
	for i := 0; i < len(n.Content); i += 2 {
		if key := n.Content[i]; !isMerge(key) && targets[key.Value] == nil {
			p.errorf(key, "unknown field %q in %s", key.Value, what)
		}
	}
	for name, target := range targets {
		value := found[name]
		if value == nil {
			continue
		}
		if node, ok := target.(**yaml.Node); ok {
			*node = value
			continue
		}
		if err := value.Decode(target); err != nil {
			p.fieldError(value, name, err)
		}
	}
	return found
}

func (p *parser) fieldError(n *yaml.Node, name string, err error) {
	var typeError *yaml.TypeError
	if errors.As(err, &typeError) {
		p.errorf(n, "invalid value for %q", name)
		return
	}
	p.errorf(n, "invalid %q: %w", name, err)
}

// collect gathers the fields of a mapping, merge keys (<<) included. The fields
// of the mapping itself have priority, then those of the first merged one.
func (p *parser) collect(n *yaml.Node, found map[string]*yaml.Node) {
	var merged []*yaml.Node
	for i := 0; i < len(n.Content); i += 2 {
		key, value := n.Content[i], n.Content[i+1]
		if isMerge(key) {
			value = resolve(value)
			if value.Kind == yaml.SequenceNode {
				merged = append(merged, value.Content...)
			} else {
				merged = append(merged, value)
			}
			continue
		}
		if found[key.Value] == nil {
			found[key.Value] = value
		}
	}
	for _, m := range merged {
		p.collect(resolve(m), found)
	}
}

func resolve(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	return n
}

func isNull(n *yaml.Node) bool { return n == nil || n.ShortTag() == "!!null" }

func isMerge(n *yaml.Node) bool { return n.ShortTag() == "!!merge" }
