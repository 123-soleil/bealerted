package channels

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"maps"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/textproto"
	"os"
	"slices"
	"time"

	commoncfg "github.com/prometheus/common/config"

	"github.com/bealerted/bealerted/internal/alertmanager"
	"github.com/bealerted/bealerted/internal/mailer"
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
		err := c.server().Send(ctx, from[0].Address, to, content, m.log)
		var (
			failed  *mailer.Error
			refused *textproto.Error
		)
		switch {
		case errors.As(err, &refused) && refused.Code >= 500, errors.As(err, &failed) && failed.Settings:
			return permanent(err)
		case failed != nil || refused != nil:
			return &unsent{err}
		}
		return err
	}, nil
}

const defaultSubject = `{{ template "email.default.subject" . }}`

// content writes the headers and the texts.
func (c email) content(m *message) ([]byte, error) {
	headers := map[string]string{"Subject": defaultSubject, "To": c.To, "From": c.From}
	maps.Copy(headers, c.Headers)
	buffer := &bytes.Buffer{}
	add := func(name, value string) { _, _ = fmt.Fprintf(buffer, "%s: %s\r\n", name, value) }
	for _, name := range slices.Sorted(maps.Keys(headers)) {
		add(name, mailer.Header(name, m.text(headers[name])))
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

// server gives the settings of the server.
func (c email) server() mailer.Server {
	_, port, _ := net.SplitHostPort(c.Smarthost)
	implicitTLS := port == "465"
	if c.ForceImplicitTLS != nil {
		implicitTLS = *c.ForceImplicitTLS
	}
	return mailer.Server{
		Address: c.Smarthost, Hello: c.Hello, Username: c.AuthUsername, Identity: c.AuthIdentity,
		Password:    func() (string, error) { return secret(c.AuthPassword, c.AuthPasswordFile) },
		Secret:      func() (string, error) { return secret(c.AuthSecret, c.AuthSecretFile) },
		TLS:         func() (*tls.Config, error) { return commoncfg.NewTLSConfig(c.TLS) },
		StartTLS:    c.RequireTLS != nil && *c.RequireTLS,
		ImplicitTLS: implicitTLS,
	}
}
