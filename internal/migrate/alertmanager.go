package migrate

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/bealerted/bealerted/internal/alertmanager"
	"github.com/bealerted/bealerted/internal/document"
)

// alertmanagerUsed are the options that the code below reads.
var alertmanagerUsed = map[string]bool{
	"config.file": true, "web.listen-address": true, "web.external-url": true, "web.config.file": true,
}

const seeCluster = "write the addresses of the API of the other instances in peers, in the section cluster"

// alertmanagerMissing has the options without equivalent, and what to do.
var alertmanagerMissing = map[string]string{
	"storage.path":                       "bealerted writes its own files, in the directory data by default, or path in storage. Copy the silences with ba-tool import-silences",
	"data.retention":                     "the expired silences are kept for 5 days",
	"silences.max-silences":              "there is no such limit",
	"silences.max-silence-size-bytes":    "there is no such limit",
	"alerts.per-alertname-limit":         "there is no such limit",
	"dispatch.start-delay":               "after a restart, bealerted waits for news of the alerts that it knew",
	"web.route-prefix":                   "bealerted answers at the root: the proxy must remove the prefix",
	"web.systemd-socket":                 "use listen or socket in the section web",
	"web.cors.origin":                    "bealerted does not let other sites use its API",
	"cluster.peer":                       seeCluster,
	"cluster.peer-timeout":               "write peer_timeout in the section cluster, with the peers",
	"cluster.tls-config":                 "write tls in the section cluster, with the peers",
	"cluster.label":                      "use a different token_file in the section cluster of each cluster",
	"enable-feature":                     "check whether you need it",
	"api.connect.max-request-body-bytes": "there is no such setting",
}

func (m *migration) alertmanager(c Command) error {
	options, err := c.options(func(name string) bool {
		return strings.HasPrefix(name, "no-") || slices.Contains([]string{"log.silences", "web.systemd-socket", "auto-gomemlimit", "cluster.allow-insecure-public-advertise-address-discovery", "version", "help", "h"}, name)
	})
	if err != nil {
		return err
	}
	file := "alertmanager.yml" // By default.
	var listen, external, web string
	for _, o := range options {
		name := "--" + o.name
		switch advice := alertmanagerMissing[o.name]; {
		case o.name == "config.file":
			file = o.value
		case o.name == "web.config.file":
			web = o.value
		case o.name == "web.external-url":
			external = o.value
		case o.name == "web.listen-address" && listen != "":
			m.missing(name, "only the first address is used: bealerted listens on one, and on a Unix socket")
		case o.name == "web.listen-address":
			listen = o.value
		case advice != "":
			if o.value != "false" && o.value != "" {
				m.missing(name, advice)
			}
		case strings.HasPrefix(o.name, "no-"), hasPrefix(o.name, "log.", "cluster.", "web.", "api.", "auto-gomemlimit", "data.maintenance-interval", "alerts.gc-interval", "dispatch.maintenance-interval"):
			m.Unneeded = append(m.Unneeded, name)
		default:
			m.missing(name, "ba-tool does not know this option")
		}
	}
	m.external("--web.external-url", external)
	if u, err := url.Parse(external); err == nil && strings.Trim(u.Path, "/") != "" {
		m.note("external_url has a path, but bealerted answers at the root: the proxy must remove it, and Prometheus must not have it in path_prefix.")
	}
	section := newMapping()
	section.set("listen", listen)
	section.set("config_file", m.path(m.from, web))
	m.root.set("web", section)
	if listen == "" {
		m.note("bealerted listens on localhost:8880, and Alertmanager on the port 9093 of all the addresses. To receive alerts from other machines, write listen in the section web.")
	}
	return m.routing(m.path(m.from, file), filepath.Join(m.from, file))
}

func (m *migration) external(option, address string) {
	if address == "" {
		return
	}
	if m.root.get("external_url") != nil {
		m.missing(option, "external_url has the one of the other program")
		return
	}
	m.root.set("external_url", address)
}

func hasPrefix(name string, prefixes ...string) bool {
	return slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(name, p) })
}

// routing copies the file, with its comments.
func (m *migration) routing(shown, path string) error {
	if filepath.IsAbs(shown) {
		path = shown
	}
	root, err := read(path)
	if err != nil {
		return err
	}
	directory := filepath.Dir(path)
	m.paths(root, directory)
	copied := newMapping()
	for i := 0; i+1 < len(root.Content); i += 2 {
		name, value := root.Content[i], root.Content[i+1]
		switch {
		case name.ShortTag() != "!!str" || !slices.Contains(alertmanager.SectionNames, name.Value):
			if !document.IsNull(document.Resolve(value)) {
				m.missing(name.Value+" in "+filepath.Base(path), "bealerted does not have it")
			}
		case name.Value == "templates" && value.Kind == yaml.SequenceNode:
			for _, item := range value.Content {
				if item.Kind == yaml.ScalarNode {
					item.Value = m.path(directory, item.Value)
				}
			}
			fallthrough
		default:
			copied.node.Content = append(copied.node.Content, name, value)
		}
	}
	if err := exact(copied); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	m.root.node.Content = append(m.root.node.Content, copied.node.Content...)
	m.Secrets = true // The addresses of most channels are secrets.
	return nil
}

// texts are the fields whose content is chosen by the person: a name in _file is not a path.
var texts = []string{
	"labels", "match", "match_re", "source_match", "source_match_re", "target_match", "target_match_re",
	"details", "headers", "fields", "payload", "custom_fields",
}

// paths changes those of the secrets and of the certificates.
func (m *migration) paths(n *yaml.Node, directory string) {
	for i, child := range n.Content {
		if n.Kind != yaml.MappingNode || i%2 == 0 {
			m.paths(child, directory) // The names have no content.
			continue
		}
		switch name := n.Content[i-1].Value; {
		case slices.Contains(texts, name):
		case child.Kind == yaml.ScalarNode && strings.HasSuffix(name, "_file"):
			child.Value = m.path(directory, child.Value)
		case name == "files" && child.Kind == yaml.SequenceNode: // Of http_headers.
			for _, item := range child.Content {
				item.Value = m.path(directory, item.Value)
			}
		default:
			m.paths(child, directory)
		}
	}
}

// exact makes sure that writing a file changes nothing of its content.
func exact(m mapping) error {
	var before, after any
	var out bytes.Buffer
	if err := m.node.Decode(&before); err != nil {
		return hide(err)
	}
	encoder := yaml.NewEncoder(&out)
	encoder.SetIndent(2)
	if err := errors.Join(encoder.Encode(m.node), encoder.Close(), yaml.Unmarshal(out.Bytes(), &after)); err != nil {
		return errors.New("it cannot be copied: do it yourself")
	}
	if !m.empty() && !reflect.DeepEqual(before, after) {
		return errors.New("a copy would change it: do it yourself")
	}
	return nil
}
