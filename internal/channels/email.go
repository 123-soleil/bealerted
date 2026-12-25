package channels

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"os"
	"slices"
	"strings"
	"time"

	commoncfg "github.com/prometheus/common/config"

	"github.com/bealerted/bealerted/internal/alertmanager"
)

type email struct{ alertmanager.Email }

// emailTimeout limits an attempt: some servers check a message for a long time.
const emailTimeout = time.Minute

func (c email) prepare(m *message) (attempt, error) {
	from, err := mail.ParseAddressList(m.text(c.From))
	if err != nil || len(from) != 1 {
		return nil, errors.New("from must be one valid address")
	}
	to, err := mail.ParseAddressList(m.text(c.To))
	if err != nil {
		return nil, fmt.Errorf("invalid addresses in to: %w", err)
	}
	content, err := c.content(m)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, emailTimeout)
		defer cancel()
		err := c.send(ctx, from[0].Address, to, content, m.log)
		var refused *textproto.Error
		if errors.As(err, &refused) && refused.Code >= 500 {
			return permanent(err)
		}
		if refused != nil {
			return &unsent{err}
		}
		return err
	}, nil
}

// content writes the headers and the texts.
func (c email) content(m *message) ([]byte, error) {
	headers := map[string]string{"Subject": `{{ template "email.default.subject" . }}`, "To": c.To, "From": c.From}
	maps.Copy(headers, c.Headers)
	buffer := &bytes.Buffer{}
	add := func(name, value string) { _, _ = fmt.Fprintf(buffer, "%s: %s\r\n", name, value) }
	for _, name := range slices.Sorted(maps.Keys(headers)) {
		add(name, headerValue(name, m.text(headers[name])))
	}
	now := time.Now()
	if headers["Message-Id"] == "" {
		host, err := os.Hostname()
		if err != nil {
			host = "localhost.localdomain"
		}
		add("Message-Id", fmt.Sprintf("<%d.%s@%s>", now.UnixNano(), rand.Text(), host))
	}
	if c.ThreadByDate != "" {
		date := ""
		if c.ThreadByDate == "daily" {
			date = now.Format(time.DateOnly)
		}
		// The same identifier as Alertmanager, so that the threads go on once it is
		// replaced. No message has it: this is enough to group them.
		hash := sha256.Sum256([]byte(m.GroupKey))
		thread := fmt.Sprintf("<alert-%x-%s@alertmanager>", hash[:8], date)
		add("References", thread)
		add("In-Reply-To", thread)
	}
	parts := multipart.NewWriter(buffer)
	add("Date", now.Format(time.RFC1123Z))
	add("Content-Type", "multipart/alternative; boundary="+parts.Boundary())
	add("MIME-Version", "1.0")
	buffer.WriteString("\r\n")
	// The preferred format is the last one.
	for _, part := range []struct{ kind, text string }{{"text/plain", m.text(c.Text)}, {"text/html", m.html(c.HTML)}} {
		if part.text == "" {
			continue
		}
		w, err := parts.CreatePart(textproto.MIMEHeader{
			"Content-Transfer-Encoding": {"quoted-printable"}, "Content-Type": {part.kind + "; charset=UTF-8"},
		})
		if err != nil {
			return nil, err
		}
		encoder := quotedprintable.NewWriter(w)
		if _, err := encoder.Write([]byte(part.text)); err != nil {
			return nil, err
		}
		if err := encoder.Close(); err != nil {
			return nil, err
		}
	}
	if err := parts.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

// headerValue encodes the characters that a header cannot have, line breaks included.
func headerValue(name, value string) string {
	encoded := mime.QEncoding.Encode("utf-8", value)
	if encoded != value && slices.Contains([]string{"From", "To", "Cc", "Reply-To"}, name) {
		// Only the names can be encoded, not the addresses.
		if list, err := mail.ParseAddressList(value); err == nil {
			texts := make([]string, len(list))
			for i, a := range list {
				texts[i] = a.String()
			}
			return strings.Join(texts, ", ")
		}
	}
	return encoded
}

func (c email) send(ctx context.Context, from string, to []*mail.Address, content []byte, log *slog.Logger) error {
	client, err := c.connect(ctx)
	if err != nil {
		return &unsent{err}
	}
	defer func() { _ = client.Close() }()
	if err := client.Mail(from); err != nil {
		return &unsent{fmt.Errorf("sender refused: %w", err)}
	}
	for _, address := range to {
		if err := client.Rcpt(address.Address); err != nil {
			return &unsent{fmt.Errorf("recipient %s refused: %w", address.Address, err)}
		}
	}
	w, err := client.Data()
	if err != nil {
		return &unsent{fmt.Errorf("message refused: %w", err)}
	}
	if _, err := w.Write(content); err != nil { // The server ignores a message without its end.
		return &unsent{err}
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("message refused: %w", err)
	}
	// The message is accepted, whatever the server answers now.
	if err := client.Quit(); err != nil {
		log.Debug("the SMTP connection did not end well", "error", err)
	}
	return nil
}

// connect returns a connection ready to send a message.
func (c email) connect(ctx context.Context) (client *smtp.Client, err error) {
	host, port, err := net.SplitHostPort(c.Smarthost)
	if err != nil {
		return nil, permanent(err)
	}
	tlsConfig, err := commoncfg.NewTLSConfig(c.TLS)
	if err != nil {
		return nil, permanent(fmt.Errorf("invalid tls_config: %w", err))
	}
	if tlsConfig.ServerName == "" {
		tlsConfig.ServerName = host
	}
	implicitTLS := port == "465"
	if c.ForceImplicitTLS != nil {
		implicitTLS = *c.ForceImplicitTLS
	}

	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", c.Smarthost)
	if err != nil {
		return nil, err
	}
	// The SMTP client does not know the context.
	context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	stream := conn
	if implicitTLS {
		stream = tls.Client(conn, tlsConfig)
	}
	defer func() {
		if err != nil {
			_ = conn.Close()
		}
	}()
	if client, err = smtp.NewClient(stream, host); err != nil {
		return nil, fmt.Errorf("no answer of the server: %w", err)
	}
	if err := client.Hello(c.Hello); err != nil {
		return nil, fmt.Errorf("EHLO refused: %w", err)
	}
	if c.RequireTLS != nil && *c.RequireTLS && !implicitTLS {
		if ok, _ := client.Extension("STARTTLS"); !ok {
			return nil, permanent(errors.New("the server does not support STARTTLS, which require_tls needs"))
		}
		if err := client.StartTLS(tlsConfig); err != nil {
			return nil, fmt.Errorf("STARTTLS failed: %w", err)
		}
	}
	if ok, mechanisms := client.Extension("AUTH"); ok && c.AuthUsername != "" {
		auth, err := c.auth(mechanisms, host)
		if err != nil {
			return nil, permanent(err)
		}
		if err := client.Auth(auth); err != nil {
			return nil, fmt.Errorf("authentication failed: %w", err)
		}
	}
	return client, nil
}

// auth chooses the first mechanism of the server that is supported and has a secret.
func (c email) auth(mechanisms, host string) (smtp.Auth, error) {
	password, err := secret(c.AuthPassword, c.AuthPasswordFile)
	if err != nil {
		return nil, err
	}
	key, err := secret(c.AuthSecret, c.AuthSecretFile)
	if err != nil {
		return nil, err
	}
	for mechanism := range strings.FieldsSeq(mechanisms) {
		switch {
		case mechanism == "CRAM-MD5" && key != "":
			return smtp.CRAMMD5Auth(c.AuthUsername, key), nil
		case mechanism == "PLAIN" && password != "":
			return smtp.PlainAuth(c.AuthIdentity, c.AuthUsername, password, host), nil
		case mechanism == "LOGIN" && password != "":
			return &loginAuth{c.AuthUsername, password}, nil
		}
	}
	return nil, fmt.Errorf("no usable authentication, the server has: %s. PLAIN and LOGIN need auth_password, CRAM-MD5 needs auth_secret", mechanisms)
}

type loginAuth struct{ username, password string }

// Start implements smtp.Auth.
func (a *loginAuth) Start(*smtp.ServerInfo) (string, []byte, error) { return "LOGIN", []byte{}, nil }

// Next implements smtp.Auth.
func (a *loginAuth) Next(question []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	switch strings.ToLower(strings.TrimSpace(string(question))) {
	case "username:":
		return []byte(a.username), nil
	case "password:":
		return []byte(a.password), nil
	}
	return nil, errors.New("unexpected question of the server")
}
