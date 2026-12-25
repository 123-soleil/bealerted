// Package client calls the HTTP API of bealerted, for the programs around it. The alerts and
// the silences also work with an Alertmanager.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	commoncfg "github.com/prometheus/common/config"

	"github.com/bealerted/bealerted/internal/alertmanager"
)

const (
	// timeout is for a whole request.
	timeout = 30 * time.Second
	// maxAnswer is far more than a server with many alerts answers.
	maxAnswer = 256 << 20
	// maxError is how much of the text of an error is shown.
	maxError = 1000
)

// Client calls one server.
type Client struct {
	base    *url.URL
	client  *http.Client
	version string
	// name is the address without its password.
	name string
}

// New returns a client for an address such as http://localhost:8880, or unix:///run/bealerted.sock
// for a Unix socket. The file has the HTTP settings, such as a password. It may be empty.
func New(address, httpFile, version string) (*Client, error) {
	base, err := url.Parse(address)
	if err != nil {
		return nil, errors.New("invalid address of the server") // The error would show its password.
	}
	settings := &commoncfg.DefaultHTTPClientConfig
	if httpFile != "" {
		if settings, err = alertmanager.LoadHTTP(httpFile); err != nil {
			return nil, err
		}
	}
	c := &Client{base: base, version: version, name: base.Redacted()}
	var options []commoncfg.HTTPClientOption
	switch {
	case base.Scheme == "unix" && base.Host == "" && base.Path != "":
		path := base.Path
		options = append(options, commoncfg.WithDialContextFunc(func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		}))
		c.base = &url.URL{Scheme: "http", Host: "localhost"}
	case (base.Scheme != "http" && base.Scheme != "https") || base.Host == "":
		return nil, errors.New("want an address such as http://localhost:8880 or unix:///run/bealerted.sock")
	}
	c.client, err = commoncfg.NewClientFromConfig(*settings, "bealerted", options...)
	return c, err
}

// StatusError is an answer other than a success.
type StatusError struct {
	Status int
	text   string
}

func (e *StatusError) Error() string { return e.text }

// Get reads an address of the API in a value.
func (c *Client) Get(ctx context.Context, path string, query url.Values, answer any) error {
	return c.do(ctx, http.MethodGet, path, query, nil, answer)
}

// Send does a request with a body, both of which may be nil as the answer.
func (c *Client) Send(ctx context.Context, method, path string, body, answer any) error {
	return c.do(ctx, method, path, nil, body, answer)
}

func (c *Client) do(ctx context.Context, method, path string, query url.Values, body, answer any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	address := c.base.JoinPath(path)
	address.RawQuery = query.Encode()
	var content io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		content = bytes.NewReader(data)
	}
	request, err := http.NewRequestWithContext(ctx, method, address.String(), content)
	if err != nil {
		return err
	}
	request.Header.Set("User-Agent", "bealerted/"+c.version)
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := c.client.Do(request)
	if err != nil {
		var inner *url.Error
		if errors.As(err, &inner) {
			err = inner.Err // Without the address, which may have a password.
		}
		return fmt.Errorf("%s does not answer: %w", c.name, err)
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(response.Body, maxAnswer))
	switch {
	case err != nil:
		return fmt.Errorf("%s stopped its answer: %w", c.name, err)
	case response.Request.Method != method:
		return fmt.Errorf("%s redirects to another address: use the final one", c.name)
	case response.StatusCode/100 != 2:
		return &StatusError{response.StatusCode, c.explain(response, data)}
	case answer == nil:
		return nil
	}
	if err := json.Unmarshal(data, answer); err != nil {
		return fmt.Errorf("%s does not answer like bealerted or an Alertmanager", c.name)
	}
	return nil
}

// explain finds the message of an error in the formats of bealerted and Alertmanager.
func (c *Client) explain(response *http.Response, data []byte) string {
	text := string(data)
	var object struct{ Message, Error string }
	if json.Unmarshal(data, &text) != nil && json.Unmarshal(data, &object) == nil {
		text = object.Message + object.Error
	}
	text = strings.TrimSpace(text)
	switch {
	case response.StatusCode == http.StatusUnauthorized:
		return c.name + " wants a password: give it with --http-config-file"
	case text == "" || strings.HasPrefix(text, "<") || strings.HasPrefix(text, "404 page"):
		return fmt.Sprintf("%s answers %s", c.name, response.Status)
	case len(text) > maxError:
		text = strings.ToValidUTF8(text[:maxError], "") + "..."
	}
	return Clean(text)
}

// Clean replaces the characters that would act on a terminal: the texts of the alerts come
// from anyone.
func Clean(text string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, text)
}
