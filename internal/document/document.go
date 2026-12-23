// Package document decodes YAML files and reports every problem with its
// position.
package document

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/VictoriaMetrics/metricsql"
	"go.yaml.in/yaml/v3"
)

// Error is a problem found in a file.
type Error struct {
	File string
	// Line and Column start at 1. Zero means that the position is unknown.
	Line   int
	Column int
	// Context tells which element has the problem, such as: group "api". It may
	// be empty.
	Context string
	Err     error
}

// Error returns the position, the context and the description of the problem.
func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString(e.File)
	if e.Line > 0 {
		fmt.Fprintf(&b, ":%d", e.Line)
		if e.Column > 0 {
			fmt.Fprintf(&b, ":%d", e.Column)
		}
	}
	b.WriteString(": ")
	if e.Context != "" {
		b.WriteString(e.Context + ": ")
	}
	b.WriteString(e.Err.Error())
	return b.String()
}

// Unwrap returns the underlying error.
func (e *Error) Unwrap() error { return e.Err }

// Header is an HTTP header. Its value may be a secret: never print it.
type Header struct {
	Name  string
	Value string
}

// Parser decodes a file and collects the problems found.
type Parser struct {
	// Context is added to the errors reported from now on.
	Context string

	file string
	errs []*Error
}

// NewParser returns a parser for the named file. The name is only used in
// errors.
func NewParser(file string) *Parser { return &Parser{file: file} }

// Err returns the problems found, as *Error values sorted by position and
// joined in a single error, or nil.
func (p *Parser) Err() error {
	slices.SortStableFunc(p.errs, func(a, b *Error) int {
		return cmp.Or(cmp.Compare(a.Line, b.Line), cmp.Compare(a.Column, b.Column))
	})
	errs := make([]error, len(p.errs))
	for i, err := range p.errs {
		errs[i] = err
	}
	return errors.Join(errs...)
}

// Count returns the number of problems found so far.
func (p *Parser) Count() int { return len(p.errs) }

// Read calls f with the root node of each YAML document that is not empty. It
// first replaces %{NAME} with the value of the environment variable NAME, if it
// exists, like VictoriaMetrics.
func (p *Parser) Read(data []byte, f func(root *yaml.Node)) {
	decoder := yaml.NewDecoder(bytes.NewReader(expandEnv(data)))
	for {
		var doc yaml.Node
		err := decoder.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			p.yamlError(nil, err)
			return
		}
		// Let the library check the whole document first: it refuses duplicate
		// keys, and aliases that are recursive or expand too much.
		var content any
		if err := doc.Decode(&content); err != nil {
			p.yamlError(&doc, err)
			continue
		}
		if content != nil {
			f(doc.Content[0])
		}
	}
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

// Errorf reports a problem at the position of n, which may be nil.
func (p *Parser) Errorf(n *yaml.Node, format string, args ...any) {
	e := &Error{File: p.file, Context: p.Context, Err: fmt.Errorf(format, args...)}
	if n != nil {
		e.Line, e.Column = n.Line, n.Column
	}
	p.errs = append(p.errs, e)
}

var yamlLine = regexp.MustCompile(`^(?:yaml: )?line (\d+): `)

// yamlError reports an error of the YAML library, which gives the line in its
// message. The position of n is used otherwise.
func (p *Parser) yamlError(n *yaml.Node, err error) {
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
		p.Errorf(at, "%s", strings.TrimPrefix(message, "yaml: "))
	}
}

// Items returns the elements of a list.
func (p *Parser) Items(n *yaml.Node, what string) []*yaml.Node {
	n = Resolve(n)
	switch {
	case IsNull(n):
		return nil
	case n.Kind != yaml.SequenceNode:
		p.Errorf(n, "%s must be a list", what)
		return nil
	}
	return n.Content
}

// Fields decodes a mapping: each known field into its target, a pointer. A
// target of type **yaml.Node receives the node itself. It returns the nodes of
// the fields found.
func (p *Parser) Fields(n *yaml.Node, what string, targets map[string]any) map[string]*yaml.Node {
	found := map[string]*yaml.Node{}
	n = Resolve(n)
	if IsNull(n) || n.Kind != yaml.MappingNode {
		p.Errorf(n, "%s must be a mapping", what)
		return found
	}
	p.collect(n, found)
	for i := 0; i < len(n.Content); i += 2 {
		if key := n.Content[i]; !isMerge(key) && targets[key.Value] == nil {
			p.Errorf(key, "unknown field %q in %s", key.Value, what)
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
			p.FieldError(value, name, err)
		}
	}
	return found
}

// FieldError reports a value that cannot be decoded, without showing it.
func (p *Parser) FieldError(n *yaml.Node, name string, err error) {
	var typeError *yaml.TypeError
	if errors.As(err, &typeError) {
		p.Errorf(n, "invalid value for %q", name)
		return
	}
	p.Errorf(n, "invalid %q: %w", name, err)
}

// collect gathers the fields of a mapping, merge keys (<<) included. The fields
// of the mapping itself have priority, then those of the first merged one.
func (p *Parser) collect(n *yaml.Node, found map[string]*yaml.Node) {
	var merged []*yaml.Node
	for i := 0; i < len(n.Content); i += 2 {
		key, value := n.Content[i], n.Content[i+1]
		if isMerge(key) {
			value = Resolve(value)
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
		p.collect(Resolve(m), found)
	}
}

// Resolve follows YAML aliases.
func Resolve(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	return n
}

// IsNull tells whether a value is missing or null.
func IsNull(n *yaml.Node) bool { return n == nil || n.ShortTag() == "!!null" }

func isMerge(n *yaml.Node) bool { return n.ShortTag() == "!!merge" }

// Duration is a duration in the format of Prometheus and vmalert: 5m, 1h30m,
// 1.5h, or a number of seconds.
type Duration time.Duration

// UnmarshalYAML implements yaml.Unmarshaler.
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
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
	*d = Duration(time.Duration(ms) * time.Millisecond)
	return nil
}

// Peek returns a text field of a mapping, or an empty string.
func (p *Parser) Peek(n *yaml.Node, name string) string {
	n = Resolve(n)
	if n == nil || n.Kind != yaml.MappingNode {
		return ""
	}
	found := map[string]*yaml.Node{}
	p.collect(n, found)
	if value := Resolve(found[name]); !IsNull(value) && value.Kind == yaml.ScalarNode {
		return value.Value
	}
	return ""
}

// NotNegative reports a value that must not be negative but is.
func (p *Parser) NotNegative(n *yaml.Node, name string, negative bool) {
	if negative {
		p.Errorf(n, "%s must not be negative", name)
	}
}

// Headers decodes HTTP headers written as "Name: value". Errors do not show
// them, as they may hold a secret.
func (p *Parser) Headers(n *yaml.Node, what string) []Header {
	var headers []Header
	for _, item := range p.Items(n, what) {
		var text string
		if err := item.Decode(&text); err != nil {
			p.FieldError(item, what, err)
			continue
		}
		name, value, ok := strings.Cut(text, ":")
		name = strings.TrimSpace(name)
		if !ok || name == "" {
			p.Errorf(item, "invalid header in %s, \"Name: value\" is expected", what)
			continue
		}
		headers = append(headers, Header{Name: name, Value: strings.TrimSpace(value)})
	}
	return headers
}
