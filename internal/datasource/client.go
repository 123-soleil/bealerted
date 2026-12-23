package datasource

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/bealerted/bealerted/internal/query"
)

// maxResponse limits the memory used by an answer.
const maxResponse = 256 << 20

// Client queries a data source. It can be used concurrently.
type Client struct {
	config Config
	http   *http.Client
}

// New returns a client for a data source. It fails if the certificates cannot be
// read. The password, token and client certificate files are read again when
// they are needed, so that they can be renewed.
func New(config Config) (*Client, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 16
	tlsConfig, err := config.TLS.load()
	if err != nil {
		return nil, fmt.Errorf("data source %q: %w", config.Name, err)
	}
	transport.TLSClientConfig = tlsConfig
	return &Client{config: config, http: &http.Client{
		Transport: transport,
		// A redirection would drop the query and could send secret headers to
		// another server.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (t TLS) load() (*tls.Config, error) {
	config := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		ServerName:         t.ServerName,
		InsecureSkipVerify: t.InsecureSkipVerify, //nolint:gosec // Explicit choice of the user.
	}
	if t.CAFile != "" {
		pem, err := os.ReadFile(t.CAFile)
		if err != nil {
			return nil, err
		}
		config.RootCAs = x509.NewCertPool()
		if !config.RootCAs.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("%s: no certificate found", t.CAFile)
		}
	}
	if t.CertFile != "" {
		load := func() (*tls.Certificate, error) {
			cert, err := tls.LoadX509KeyPair(t.CertFile, t.KeyFile)
			return &cert, err
		}
		if _, err := load(); err != nil {
			return nil, err
		}
		config.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return load() }
	}
	return config, nil
}

// Name returns the name of the data source.
func (c *Client) Name() string { return c.config.Name }

// Query evaluates an expression. An error means that the result is unknown, not
// that it is empty.
func (c *Client) Query(ctx context.Context, q Query) (Result, error) {
	result, err := c.query(ctx, q)
	if err != nil {
		return Result{}, fmt.Errorf("data source %q: %w", c.config.Name, err)
	}
	return result, nil
}

func (c *Client) query(ctx context.Context, q Query) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, c.config.Timeout)
	defer cancel()
	request, err := c.request(ctx, q)
	if err != nil {
		return Result{}, err
	}
	response, err := c.http.Do(request)
	if err != nil {
		return Result{}, c.explain(ctx, err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxResponse+1))
	if err != nil {
		return Result{}, c.explain(ctx, err)
	}
	if len(body) > maxResponse {
		return Result{}, fmt.Errorf("the response is larger than %d MiB", maxResponse>>20)
	}
	if response.StatusCode != http.StatusOK {
		return Result{}, statusError(response, body)
	}
	return c.parse(body)
}

// explain makes a network error clear. It drops the URL, which may hold a token.
func (c *Client) explain(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("no response within %s: %w", c.config.Timeout, context.DeadlineExceeded)
	}
	var urlError *url.Error
	if errors.As(err, &urlError) {
		return urlError.Err
	}
	return err
}

func (c *Client) request(ctx context.Context, q Query) (*http.Request, error) {
	form := url.Values{}
	maps.Copy(form, q.Params)
	form.Set("query", q.Expr)
	form.Set("time", timestamp(q.Time))
	path := "/api/v1/query"
	switch c.config.Type {
	case VictoriaMetrics:
		if q.Interval > 0 {
			form.Set("step", strconv.FormatFloat(q.Interval.Seconds(), 'f', -1, 64)+"s")
		}
	case VictoriaLogs:
		path = "/select/logsql/stats_query"
		filtered, err := query.HasTimeFilter(q.Expr)
		if err != nil {
			return nil, err
		}
		if !filtered {
			// Without a range, the query would read all the logs.
			if q.Interval <= 0 {
				return nil, errors.New("the query has no time filter and no evaluation interval")
			}
			form.Set("start", timestamp(q.Time.Add(-q.Interval)))
			form.Set("end", timestamp(q.Time))
		}
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.config.URL.JoinPath(path).String(), strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	// Not sent, but tells net/http that the query can be sent again when the
	// server has closed an idle connection.
	request.Header["Idempotency-Key"] = []string{}
	if err := c.authenticate(request); err != nil {
		return nil, err
	}
	for _, header := range c.config.Headers {
		setHeader(request, header.Name, header.Value)
	}
	for _, header := range q.Headers {
		setHeader(request, header.Name, header.Value)
	}
	return request, nil
}

func setHeader(request *http.Request, name, value string) {
	if strings.EqualFold(name, "Host") {
		request.Host = value
		return
	}
	request.Header.Set(name, value)
}

func timestamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func (c *Client) authenticate(request *http.Request) error {
	switch {
	case c.config.Username != "":
		password, err := secret(c.config.Password, c.config.PasswordFile)
		if err != nil {
			return err
		}
		request.SetBasicAuth(c.config.Username, password)
	case c.config.BearerToken != "" || c.config.BearerTokenFile != "":
		token, err := secret(c.config.BearerToken, c.config.BearerTokenFile)
		if err != nil {
			return err
		}
		request.Header.Set("Authorization", "Bearer "+token)
	}
	return nil
}

func secret(value, file string) (string, error) {
	if file == "" {
		return value, nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

type response struct {
	Status    string   `json:"status"`
	Error     string   `json:"error"`
	Warnings  []string `json:"warnings"`
	IsPartial bool     `json:"isPartial"`
	Data      struct {
		ResultType string          `json:"resultType"`
		Result     json.RawMessage `json:"result"`
	} `json:"data"`
}

// statusError describes an HTTP error, with the message of the server if there is
// one.
func statusError(r *http.Response, body []byte) error {
	var parsed response
	if json.Unmarshal(body, &parsed) == nil && parsed.Error != "" {
		return fmt.Errorf("HTTP status %s: %s", r.Status, parsed.Error)
	}
	const limit = 300
	text := strings.Join(strings.Fields(strings.ToValidUTF8(string(body[:min(len(body), limit)]), "")), " ")
	if text == "" {
		return fmt.Errorf("HTTP status %s", r.Status)
	}
	return fmt.Errorf("HTTP status %s: %s", r.Status, text)
}

func (c *Client) parse(body []byte) (Result, error) {
	var parsed response
	if err := json.Unmarshal(body, &parsed); err != nil {
		return Result{}, fmt.Errorf("invalid response: %w", err)
	}
	if parsed.Status != "success" {
		return Result{}, fmt.Errorf("the query failed: status %q: %s", parsed.Status, parsed.Error)
	}
	result := Result{Partial: parsed.IsPartial, Warnings: parsed.Warnings}
	switch parsed.Data.ResultType {
	case "scalar":
		var v value
		if err := json.Unmarshal(parsed.Data.Result, &v); err != nil {
			return Result{}, fmt.Errorf("invalid response: %w", err)
		}
		result.Samples = []Sample{{Labels: map[string]string{}, Value: float64(v)}}
	case "vector":
		var series []struct {
			Metric map[string]string `json:"metric"`
			Value  *value            `json:"value"`
		}
		if err := json.Unmarshal(parsed.Data.Result, &series); err != nil {
			return Result{}, fmt.Errorf("invalid response: %w", err)
		}
		for _, s := range series {
			if s.Value == nil {
				return Result{}, fmt.Errorf("the series %v has no value: native histograms are not supported, use a function such as histogram_quantile", s.Metric)
			}
			if s.Metric == nil {
				s.Metric = map[string]string{}
			}
			if name, ok := s.Metric["__name__"]; ok && c.config.Type.Logs() {
				// The name of the stats function: a query may have several, which
				// must remain distinct. Same label as vmalert.
				delete(s.Metric, "__name__")
				s.Metric["stats_result"] = name
			}
			result.Samples = append(result.Samples, Sample{Labels: s.Metric, Value: float64(*s.Value)})
		}
	default:
		return Result{}, fmt.Errorf("unexpected result type %q, want an instant vector or a scalar", parsed.Data.ResultType)
	}
	return result, nil
}

// value is a [timestamp, "value"] pair.
type value float64

func (v *value) UnmarshalJSON(data []byte) error {
	var pair []any
	if err := json.Unmarshal(data, &pair); err != nil {
		return err
	}
	if len(pair) != 2 {
		return fmt.Errorf("a value must be a pair, got %s", data)
	}
	text, ok := pair[1].(string)
	if !ok {
		return fmt.Errorf("a value must be a string, got %s", data)
	}
	number, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return err
	}
	*v = value(number)
	return nil
}
