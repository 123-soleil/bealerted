// Package webpush sends notifications to browsers, even closed ones, through the push service of
// each browser (RFC 8030). The content is encrypted for the browser (RFC 8291), and signed so that
// nobody else can use the subscription (RFC 8292).
package webpush

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// maxEndpoint is far more than the addresses of the push services.
	maxEndpoint = 1000
	// maxKey is more than the longest key, which has 88 characters.
	maxKey = 100
	// recordSize is that of the encrypted content, which has only one record.
	recordSize = 4096
	// tokenLife must be one day at most.
	tokenLife = 12 * time.Hour
)

// services are the push services of the browsers. Without them, anyone could make the program send
// requests anywhere, even inside of the network. A dot at the start allows the names that end so.
var services = []string{
	"fcm.googleapis.com",         // Chrome, Edge on Android, Opera, Brave, Samsung Internet
	".push.services.mozilla.com", // Firefox
	".notify.windows.com",        // Edge
	".push.apple.com",            // Safari
}

// Subscription is what a browser gives to receive notifications: PushSubscription.toJSON().
type Subscription struct {
	// Endpoint is a secret address, at the push service.
	Endpoint string `json:"endpoint"`
	Keys     Keys   `json:"keys"`
}

// Keys encrypt what the browser receives. They are in base64url.
type Keys struct {
	P256dh string `json:"p256dh"`
	Auth   string `json:"auth"`
}

// Check finds what is wrong in a subscription that comes from anyone.
func (s Subscription) Check() error {
	u, err := url.Parse(s.Endpoint)
	if err != nil || len(s.Endpoint) > maxEndpoint || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Fragment != "" || !known(u.Hostname()) {
		return errors.New("the endpoint is not the one of a known push service")
	}
	_, _, err = s.keys()
	return err
}

func known(host string) bool {
	for _, service := range services {
		if host == service || service[0] == '.' && strings.HasSuffix(host, service) {
			return true
		}
	}
	return false
}

func (s Subscription) keys() (*ecdh.PublicKey, []byte, error) {
	if len(s.Keys.P256dh) > maxKey || len(s.Keys.Auth) > maxKey {
		return nil, nil, errors.New("a key is too long")
	}
	public, err := decode(s.Keys.P256dh)
	if err != nil {
		return nil, nil, errors.New("invalid key p256dh")
	}
	key, err := ecdh.P256().NewPublicKey(public)
	if err != nil {
		return nil, nil, errors.New("invalid key p256dh")
	}
	auth, err := decode(s.Keys.Auth)
	if err != nil || len(auth) != 16 {
		return nil, nil, errors.New("invalid key auth")
	}
	return key, auth, nil
}

func decode(text string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(text, "="))
}

func encode(data []byte) string { return base64.RawURLEncoding.EncodeToString(data) }

// Encrypt writes a content that only the browser can read.
func (s Subscription) Encrypt(content []byte) ([]byte, error) {
	theirs, auth, err := s.keys()
	if err != nil {
		return nil, err
	}
	// Each message has its own key and its own salt, so the nonce can always be the same.
	ours, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	_, _ = rand.Read(salt) // It never fails.
	shared, err := ours.ECDH(theirs)
	if err != nil {
		return nil, err
	}
	public := ours.PublicKey().Bytes()
	secret, err := hkdf.Key(sha256.New, shared, auth, "WebPush: info\x00"+string(theirs.Bytes())+string(public), 32)
	if err != nil {
		return nil, err
	}
	key, err := hkdf.Key(sha256.New, secret, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, secret, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	header := append(salt, binary.BigEndian.AppendUint32(nil, recordSize)...)
	header = append(append(header, byte(len(public))), public...)
	// The byte 2 marks the end of the last record.
	plain := append(bytes.Clone(content), 2)
	if len(header)+len(plain)+gcm.Overhead() > recordSize {
		return nil, errors.New("the notification is too long")
	}
	return gcm.Seal(header, nonce, plain, nil), nil
}

// Key identifies the program for the push services. Browsers give a subscription for one key only,
// so it must be kept.
type Key struct{ private *ecdsa.PrivateKey }

// NewKey returns another key each time.
func NewKey() (Key, error) {
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	return Key{private}, err
}

// MarshalText writes the private key, to keep it.
func (k Key) MarshalText() ([]byte, error) {
	if k.private == nil {
		return nil, nil
	}
	raw, err := k.private.Bytes()
	return []byte(encode(raw)), err
}

// UnmarshalText reads what MarshalText wrote.
func (k *Key) UnmarshalText(text []byte) error {
	if len(text) == 0 {
		k.private = nil
		return nil
	}
	raw, err := decode(string(text))
	if err == nil {
		k.private, err = ecdsa.ParseRawPrivateKey(elliptic.P256(), raw)
	}
	if err != nil {
		return errors.New("invalid private key") // The error must not show it.
	}
	return nil
}

// IsZero tells that there is no key yet.
func (k Key) IsZero() bool { return k.private == nil }

// Public returns what the page gives to the browser: applicationServerKey.
func (k Key) Public() (string, error) {
	raw, err := k.private.PublicKey.Bytes()
	return encode(raw), err
}

// authorization proves to a push service that the request comes from the owner of the key. The
// contact is an address, https or mailto, where the service can complain.
func (k Key) authorization(endpoint, contact string, now time.Time) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", errors.New("invalid endpoint")
	}
	claims, err := json.Marshal(map[string]any{"aud": u.Scheme + "://" + u.Host, "exp": now.Add(tokenLife).Unix(), "sub": contact})
	if err != nil {
		return "", err
	}
	token := encode([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + encode(claims)
	hash := sha256.Sum256([]byte(token))
	r, s, err := ecdsa.Sign(rand.Reader, k.private, hash[:])
	if err != nil {
		return "", err
	}
	signature := make([]byte, 64)
	r.FillBytes(signature[:32])
	s.FillBytes(signature[32:])
	public, err := k.Public()
	return "vapid t=" + token + "." + encode(signature) + ", k=" + public, err
}

// ErrGone tells that the browser no longer wants notifications: the subscription is over.
var ErrGone = errors.New("the subscription is over")

// Unreachable is the error of a push service that does not answer.
type Unreachable struct{ err error }

func (u *Unreachable) Error() string { return u.err.Error() }

// Unwrap gives the cause.
func (u *Unreachable) Unwrap() error { return u.err }

// client does not follow the redirections, which could lead anywhere.
var client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// Send gives a content to the push service, which keeps it for a while if the browser is closed.
// The errors never show the endpoint.
func (k Key) Send(ctx context.Context, s Subscription, contact string, content []byte, keep time.Duration) error {
	if err := s.Check(); err != nil {
		return err
	}
	body, err := s.Encrypt(content)
	if err != nil {
		return err
	}
	authorization, err := k.authorization(s.Endpoint, contact, time.Now())
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.Endpoint, bytes.NewReader(body))
	if err != nil {
		return errors.New("invalid endpoint")
	}
	for name, value := range map[string]string{
		"Authorization": authorization, "Content-Encoding": "aes128gcm", "Content-Type": "application/octet-stream", "TTL": strconv.Itoa(int(keep.Seconds())),
	} {
		request.Header.Set(name, value)
	}
	response, err := client.Do(request)
	if err != nil {
		var failed *url.Error
		if errors.As(err, &failed) {
			err = failed.Err
		}
		return &Unreachable{fmt.Errorf("%s: %w", request.URL.Hostname(), err)}
	}
	_ = response.Body.Close()
	switch {
	case response.StatusCode/100 == 2:
		return nil
	case response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusGone:
		return ErrGone
	}
	return fmt.Errorf("%s answers %s", request.URL.Hostname(), response.Status)
}
