package test

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bealerted/bealerted/internal/webpush"
)

var raw64 = base64.RawURLEncoding

// pushBrowser is a browser that receives notifications.
type pushBrowser struct {
	key  *ecdh.PrivateKey
	auth []byte
}

func newPushBrowser(t *testing.T) *pushBrowser {
	t.Helper()
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return &pushBrowser{key, []byte(rand.Text())[:16]}
}

func (b *pushBrowser) subscription(endpoint string) webpush.Subscription {
	return webpush.Subscription{Endpoint: endpoint, Keys: webpush.Keys{P256dh: raw64.EncodeToString(b.key.PublicKey().Bytes()), Auth: raw64.EncodeToString(b.auth)}}
}

// decrypt reads a content as RFC 8291 and RFC 8188 tell, without the code of the program.
func (b *pushBrowser) decrypt(body []byte) (string, error) {
	if len(body) < 21+65 || body[20] != 65 || binary.BigEndian.Uint32(body[16:20]) != 4096 {
		return "", errors.New("invalid header")
	}
	salt, sender, sealed := body[:16], body[21:86], body[86:]
	public, err := ecdh.P256().NewPublicKey(sender)
	if err != nil {
		return "", err
	}
	shared, err := b.key.ECDH(public)
	if err != nil {
		return "", err
	}
	derive := func(secret, salt []byte, info string, size int) []byte {
		key, _ := hkdf.Key(sha256.New, secret, salt, info, size)
		return key
	}
	secret := derive(shared, b.auth, "WebPush: info\x00"+string(b.key.PublicKey().Bytes())+string(sender), 32)
	block, err := aes.NewCipher(derive(secret, salt, "Content-Encoding: aes128gcm\x00", 16))
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	plain, err := gcm.Open(nil, derive(secret, salt, "Content-Encoding: nonce\x00", 12), sealed, nil)
	if err != nil {
		return "", err
	}
	text, end := strings.CutSuffix(strings.TrimRight(string(plain), "\x00"), "\x02")
	if !end {
		return "", errors.New("no end")
	}
	return text, nil
}

// pushService takes the place of the ones of all the browsers.
type pushService struct {
	mu       sync.Mutex
	requests []*http.Request
	bodies   [][]byte
	// answers has the status of some paths. The others get 201.
	answers map[string]int
}

func newPushService(t *testing.T) *pushService {
	t.Helper()
	s := &pushService{answers: map[string]int{}}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.requests, s.bodies = append(s.requests, r), append(s.bodies, body)
		if status := s.answers[r.URL.Path]; status != 0 {
			w.Header().Set("Location", "https://fcm.googleapis.com/elsewhere")
			w.WriteHeader(status)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(server.Close)
	before := http.DefaultTransport
	transport := before.(*http.Transport).Clone()
	direct := transport.DialContext
	transport.DialTLSContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := direct(ctx, network, server.Listener.Addr().String())
		if err != nil {
			return nil, err
		}
		return tls.Client(conn, &tls.Config{InsecureSkipVerify: true}), nil //nolint:gosec // The names are those of real services.
	}
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = before })
	return s
}

func (s *pushService) answer(path string, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answers[path] = status
}

func (s *pushService) all() ([]*http.Request, [][]byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests, s.bodies
}

// checkVAPID verifies the signature of a request, as RFC 8292 tells.
func checkVAPID(t *testing.T, r *http.Request, public, contact string) {
	t.Helper()
	token, key, _ := strings.Cut(strings.TrimPrefix(r.Header.Get("Authorization"), "vapid t="), ", k=")
	parts := strings.Split(token, ".")
	if key != public || len(parts) != 3 {
		t.Fatalf("authorization: %s, want the key %s", r.Header.Get("Authorization"), public)
	}
	raw, err := raw64.DecodeString(public)
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), raw)
	if err != nil {
		t.Fatal(err)
	}
	signature, err := raw64.DecodeString(parts[2])
	hash := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err != nil || len(signature) != 64 || !ecdsa.Verify(verifier, hash[:], new(big.Int).SetBytes(signature[:32]), new(big.Int).SetBytes(signature[32:])) {
		t.Errorf("invalid signature: %v", err)
	}
	var claims struct {
		Aud, Sub string
		Exp      int64
	}
	content, _ := raw64.DecodeString(parts[1])
	if err := json.Unmarshal(content, &claims); err != nil {
		t.Fatal(err)
	}
	if left := time.Until(time.Unix(claims.Exp, 0)); claims.Aud != "https://"+r.Host || claims.Sub != contact || left < time.Hour || left > 24*time.Hour {
		t.Errorf("claims: %s", content)
	}
}

func TestWebPushEncryption(t *testing.T) {
	// The example of RFC 8291 proves that the browser of these tests is right.
	decode := func(text string) []byte {
		data, err := raw64.DecodeString(text)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	key, err := ecdh.P256().NewPrivateKey(decode("q1dXpw3UpT5VOmu_cf_v6ih07Aems3njxI-JWgLcM94"))
	if err != nil {
		t.Fatal(err)
	}
	example := &pushBrowser{key, decode("BTBZMqHH6r4Tts7J_aSIgg")}
	const want = "When I grow up, I want to be a watermelon"
	body := decode("DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN")
	if got, err := example.decrypt(body); err != nil || got != want {
		t.Fatalf("the example of the RFC: %q, %v", got, err)
	}

	browser := newPushBrowser(t)
	subscription := browser.subscription("https://fcm.googleapis.com/x")
	for _, text := range []string{"", want, "é" + strings.Repeat("a", 3900)} {
		sealed, err := subscription.Encrypt([]byte(text))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := browser.decrypt(sealed); err != nil || got != text {
			t.Errorf("decrypted: %.50q, %v", got, err)
		}
		again, _ := subscription.Encrypt([]byte(text))
		if string(again) == string(sealed) {
			t.Error("the same key is used twice")
		}
	}
	if _, err := subscription.Encrypt(make([]byte, 5000)); err == nil {
		t.Error("too long, but accepted")
	}
}

func TestWebPushSubscription(t *testing.T) {
	browser := newPushBrowser(t)
	for endpoint, valid := range map[string]bool{
		"https://fcm.googleapis.com/fcm/send/abc":                 true,
		"https://updates.push.services.mozilla.com/wpush/v2/ab":   true,
		"https://wns2-par02p.notify.windows.com/w/?token=a":       true,
		"https://web.push.apple.com/abc":                          true,
		"":                                                        false,
		"http://fcm.googleapis.com/x":                             false,
		"https://fcm.googleapis.com:8443/x":                       false,
		"https://a@fcm.googleapis.com/x":                          false,
		"https://evilfcm.googleapis.com/x":                        false,
		"https://evil.example/x?.apple.com":                       false,
		"https://.push.apple.com.evil.test/x":                     false,
		"https://127.0.0.1/x":                                     false,
		"https://localhost/x":                                     false,
		"https://fcm.googleapis.com/" + strings.Repeat("a", 1000): false,
	} {
		if err := browser.subscription(endpoint).Check(); (err == nil) != valid {
			t.Errorf("%.80s: %v", endpoint, err)
		}
	}
	for _, change := range []func(*webpush.Subscription){
		func(s *webpush.Subscription) { s.Keys.P256dh = "" },
		func(s *webpush.Subscription) { s.Keys.P256dh = raw64.EncodeToString(make([]byte, 65)) },
		func(s *webpush.Subscription) { s.Keys.Auth = "YQ" },
		func(s *webpush.Subscription) { s.Keys.Auth = "%" },
		func(s *webpush.Subscription) { s.Keys.P256dh += strings.Repeat("=", 1000) },
		func(s *webpush.Subscription) { s.Keys.Auth += strings.Repeat("\n", 1000) },
	} {
		s := browser.subscription("https://fcm.googleapis.com/x")
		change(&s)
		if s.Check() == nil {
			t.Errorf("invalid keys accepted: %+v", s.Keys)
		}
	}
}

func TestWebPushSend(t *testing.T) {
	service := newPushService(t)
	key, err := webpush.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	// The key is the same once it is read again.
	text, err := key.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	var kept webpush.Key
	if err := kept.UnmarshalText(text); err != nil {
		t.Fatal(err)
	}
	public, _ := key.Public()
	if again, _ := kept.Public(); again != public {
		t.Error("another key")
	}
	if err := kept.UnmarshalText([]byte("secret")); err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("invalid key: %v", err)
	}

	browser := newPushBrowser(t)
	send := func(path string) error {
		return key.Send(t.Context(), browser.subscription("https://fcm.googleapis.com"+path), "https://status.example.com/", []byte("hello"), time.Hour)
	}
	if err := send("/ok"); err != nil {
		t.Fatal(err)
	}
	requests, bodies := service.all()
	if got, err := browser.decrypt(bodies[0]); err != nil || got != "hello" {
		t.Errorf("received: %q, %v", got, err)
	}
	if h := requests[0].Header; h.Get("TTL") != "3600" || h.Get("Content-Encoding") != "aes128gcm" {
		t.Errorf("headers: %v", h)
	}
	checkVAPID(t, requests[0], public, "https://status.example.com/")

	for status, gone := range map[int]bool{404: true, 410: true, 400: false, 429: false, 503: false, 307: false} {
		service.answer("/secret", status)
		before, _ := service.all()
		err := send("/secret")
		if err == nil || errors.Is(err, webpush.ErrGone) != gone || strings.Contains(err.Error(), "secret") {
			t.Errorf("%d: %v", status, err)
		}
		if after, _ := service.all(); len(after) != len(before)+1 {
			t.Errorf("%d: a redirection is followed", status)
		}
	}
}
