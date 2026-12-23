// Package datasource queries VictoriaMetrics, VictoriaLogs and Prometheus.
package datasource

import (
	"net/url"
	"time"

	"github.com/bealerted/bealerted/internal/document"
	"github.com/bealerted/bealerted/internal/query"
)

// Type is a kind of data source.
type Type string

// Supported types.
const (
	VictoriaMetrics Type = "victoriametrics"
	VictoriaLogs    Type = "victorialogs"
	Prometheus      Type = "prometheus"
)

// Language returns the query language, or an empty string if the type is
// unknown.
func (t Type) Language() query.Language {
	switch t {
	case VictoriaMetrics:
		return query.MetricsQL
	case VictoriaLogs:
		return query.LogsQL
	case Prometheus:
		return query.PromQL
	}
	return ""
}

// Logs tells whether the data source holds logs rather than metrics.
func (t Type) Logs() bool { return t == VictoriaLogs }

// Config describes a data source.
type Config struct {
	// Name identifies the data source in the rules.
	Name string
	Type Type
	// URL is the address of the server, with a path if it is behind a prefix.
	URL *url.URL
	// Timeout is the maximum duration of a query.
	Timeout time.Duration
	// Headers are added to every query.
	Headers []document.Header

	// Username enables basic authentication. The password comes from Password or
	// PasswordFile.
	Username     string
	Password     string
	PasswordFile string
	// BearerToken or BearerTokenFile enables bearer authentication.
	BearerToken     string
	BearerTokenFile string

	TLS TLS
}

// TLS holds the TLS settings. The zero value uses the system certificates.
type TLS struct {
	CAFile string
	// CertFile and KeyFile are the client certificate.
	CertFile           string
	KeyFile            string
	ServerName         string
	InsecureSkipVerify bool
}

// Query is an expression to evaluate.
type Query struct {
	Expr string
	// Time is the evaluation time.
	Time time.Time
	// Interval is the evaluation interval of the group. VictoriaMetrics uses it
	// as the step. VictoriaLogs reads the logs of this duration before Time,
	// unless the expression has its own time filter.
	Interval time.Duration
	// Headers are added to those of the data source, and replace the ones with
	// the same name.
	Headers []document.Header
	// Params are additional URL parameters.
	Params url.Values
}

// Result is the answer to a query.
type Result struct {
	Samples []Sample
	// Partial means that some data is missing, because a part of the server is
	// not available. A missing sample does not mean that an alert is resolved.
	Partial bool
	// Warnings come from the server.
	Warnings []string
}

// Sample is the value of a series.
type Sample struct {
	Labels map[string]string
	Value  float64
}
