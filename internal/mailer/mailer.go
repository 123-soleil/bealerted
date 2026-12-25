// Package mailer sends a message, already written, to an SMTP server.
package mailer

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"slices"
	"strings"
	"time"
)

// Server is an SMTP server and how to use it.
type Server struct {
	// Address is host:port, and Hello the name to give to the server.
	Address, Hello string
	// Username is empty without authentication, and Identity almost always.
	Username, Identity string
	// Password and Secret are read again for each message, so that they can be renewed. The latter
	// is for CRAM-MD5, and may be nil.
	Password, Secret func() (string, error)
	// TLS is read again too.
	TLS func() (*tls.Config, error)
	// StartTLS refuses to go on without encryption. ImplicitTLS encrypts from the first byte.
	StartTLS, ImplicitTLS bool
}

// Error is a failure before the server had the whole message: nobody gets it.
type Error struct {
	Err error
	// Settings tells that the server or its settings must change first.
	Settings bool
	// Recipient tells that the server refused an address.
	Recipient bool
}

func (e *Error) Error() string { return e.Err.Error() }

// Unwrap gives the cause.
func (e *Error) Unwrap() error { return e.Err }

func wrong(err error) error { return &Error{Err: err, Settings: true} }

// Send sends a message. After an error that is not an Error, it may have arrived.
func (s Server) Send(ctx context.Context, from string, to []*mail.Address, content []byte, log *slog.Logger) error {
	client, err := s.connect(ctx)
	if err != nil {
		if errors.As(err, new(*Error)) {
			return err
		}
		return &Error{Err: err}
	}
	defer func() { _ = client.Close() }()
	if err := client.Mail(from); err != nil {
		return &Error{Err: fmt.Errorf("sender refused: %w", err)}
	}
	for _, address := range to {
		if err := client.Rcpt(address.Address); err != nil {
			return &Error{Err: fmt.Errorf("recipient %s refused: %w", address.Address, err), Recipient: true}
		}
	}
	w, err := client.Data()
	if err != nil {
		return &Error{Err: fmt.Errorf("message refused: %w", err)}
	}
	if _, err := w.Write(content); err != nil { // The server ignores a message without its end.
		return &Error{Err: err}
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
func (s Server) connect(ctx context.Context) (client *smtp.Client, err error) {
	host, _, err := net.SplitHostPort(s.Address)
	if err != nil {
		return nil, wrong(err)
	}
	tlsConfig, err := s.TLS()
	if err != nil {
		return nil, wrong(fmt.Errorf("invalid tls_config: %w", err))
	}
	if tlsConfig.ServerName == "" {
		tlsConfig.ServerName = host
	}

	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", s.Address)
	if err != nil {
		return nil, err
	}
	// The SMTP client does not know the context.
	context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	stream := conn
	if s.ImplicitTLS {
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
	if err := client.Hello(s.Hello); err != nil {
		return nil, fmt.Errorf("EHLO refused: %w", err)
	}
	if s.StartTLS && !s.ImplicitTLS {
		if ok, _ := client.Extension("STARTTLS"); !ok {
			return nil, wrong(errors.New("the server does not support STARTTLS, which require_tls needs"))
		}
		if err := client.StartTLS(tlsConfig); err != nil {
			return nil, fmt.Errorf("STARTTLS failed: %w", err)
		}
	}
	if ok, mechanisms := client.Extension("AUTH"); ok && s.Username != "" {
		auth, err := s.auth(mechanisms, host)
		if err != nil {
			return nil, wrong(err)
		}
		if err := client.Auth(auth); err != nil {
			return nil, fmt.Errorf("authentication failed: %w", err)
		}
	}
	return client, nil
}

// auth chooses the first mechanism of the server that is supported and has a secret.
func (s Server) auth(mechanisms, host string) (smtp.Auth, error) {
	password, err := s.Password()
	if err != nil {
		return nil, err
	}
	key := ""
	if s.Secret != nil {
		if key, err = s.Secret(); err != nil {
			return nil, err
		}
	}
	for mechanism := range strings.FieldsSeq(mechanisms) {
		switch {
		case mechanism == "CRAM-MD5" && key != "":
			return smtp.CRAMMD5Auth(s.Username, key), nil
		case mechanism == "PLAIN" && password != "":
			return smtp.PlainAuth(s.Identity, s.Username, password, host), nil
		case mechanism == "LOGIN" && password != "":
			return &loginAuth{s.Username, password}, nil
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

// Header encodes the characters that a header cannot have, line breaks included.
func Header(name, value string) string {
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
