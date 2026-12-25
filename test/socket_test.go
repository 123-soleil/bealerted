package test

import (
	"context"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bealerted/bealerted/internal/config"
)

// socketDir returns a short directory: the path of a socket is limited to about 100 characters.
func socketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ba") //nolint:usetesting // The path of t.TempDir is too long.
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func overSocket(path string) *http.Client {
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		},
	}}
}

func statusOf(t *testing.T, c *http.Client, address, user string) int {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, address, nil)
	if err != nil {
		t.Fatal(err)
	}
	if user != "" {
		r.SetBasicAuth(user, "hello")
	}
	response, err := c.Do(r)
	if err != nil {
		t.Errorf("%s: %v", address, err)
		return 0
	}
	_ = response.Body.Close()
	return response.StatusCode
}

// runUntil starts bealerted and waits until it is started. The result stops it.
func runUntil(t *testing.T, logs *safeBuffer, args ...string) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- runCLI(ctx, logs, append([]string{"run", "--storage-path", ""}, args...)...) }()
	waitFor(t, "start", func() bool { return strings.Contains(logs.String(), "msg=started") })
	return func() {
		t.Helper()
		cancel()
		if code := <-done; code != 0 {
			t.Errorf("exit code = %d: %s", code, logs)
		}
	}
}

func TestSocket(t *testing.T) {
	dir := socketDir(t)
	path := filepath.Join(dir, "b.sock")
	conf := writeRules(t, dir, "b.yml", `
route: {receiver: a}
receivers: [{name: a}]
web:
  listen: 127.0.0.1:0
  socket: b.sock
  socket_mode: 0660
  allowed_hosts: [alerts.example.com]
  basic_auth_users: {alice: '`+hashed(t, "hello")+`'}
`)
	// A crash left a socket, that nobody uses.
	stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	stale.SetUnlinkOnClose(false)
	_ = stale.Close()

	logs := &safeBuffer{}
	stop := runUntil(t, logs, "--config", conf)
	info, err := os.Stat(path)
	if err != nil || info.Mode() != fs.ModeSocket|0o660 {
		t.Fatalf("socket = %v, %v", info, err)
	}
	tcp := regexp.MustCompile(`address=(127\.0\.0\.1:\d+)`).FindStringSubmatch(logs.String())
	if tcp == nil {
		t.Fatalf("no TCP address: %s", logs)
	}
	// Both give the same, with the same passwords.
	for name, c := range map[string]struct {
		client  *http.Client
		address string
	}{"socket": {overSocket(path), "http://localhost"}, "TCP": {&http.Client{Timeout: 5 * time.Second}, "http://" + tcp[1]}} {
		for page, want := range map[string]int{"/api/v2/alerts": 200, "/metrics": 200, "/": 200} {
			if got := statusOf(t, c.client, c.address+page, "alice"); got != want {
				t.Errorf("%s: %s: status %d, want %d", name, page, got, want)
			}
		}
		if got := statusOf(t, c.client, c.address+"/api/v2/alerts", ""); got != 401 {
			t.Errorf("%s: status %d without password, want 401", name, got)
		}
	}

	// All the settings of the section work together.
	for host, want := range map[string]int{"alerts.example.com": 200, "other.example.com": 403} {
		if got := statusOf(t, overSocket(path), "http://"+host+"/api/v2/alerts", "alice"); got != want {
			t.Errorf("%s: status %d, want %d", host, got, want)
		}
	}

	// Another instance does not take the socket of the first one.
	other := &safeBuffer{}
	if code := runCLI(t.Context(), other, "run", "--storage-path", "", "--config", conf); code != 1 || !strings.Contains(other.String(), "another program uses it") {
		t.Errorf("exit code = %d: %s", code, other)
	}
	if got := statusOf(t, overSocket(path), "http://localhost/-/healthy", ""); got != 200 {
		t.Errorf("status %d after another instance", got)
	}
	stop()
	if _, err := os.Lstat(path); err == nil {
		t.Error("the socket remains after the stop")
	}
}

// Without a TCP address, and with the option of the command line.
func TestSocketAlone(t *testing.T) {
	dir := socketDir(t)
	conf := writeRules(t, dir, "b.yml", "route: {receiver: a}\nreceivers: [{name: a}]\nweb: {listen: '', socket: unused.sock, socket_mode: 0600}\n")
	path, logs := filepath.Join(dir, "option.sock"), &safeBuffer{}
	stop := runUntil(t, logs, "--config", conf, "--socket", path)
	defer stop()
	if got := statusOf(t, overSocket(path), "http://localhost/api/v2/status", ""); got != 200 {
		t.Errorf("status %d", got)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("socket = %v, %v", info, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "unused.sock")); err == nil || strings.Count(logs.String(), "msg=listening") != 1 {
		t.Errorf("it listens elsewhere: %s", logs)
	}
}

func TestSocketHTTPS(t *testing.T) {
	dir := socketDir(t)
	a := newAuthority(t)
	cert, key := a.issue("localhost")
	writeRules(t, dir, "server.crt", cert)
	writeRules(t, dir, "server.key", key)
	conf := writeRules(t, dir, "b.yml", "route: {receiver: a}\nreceivers: [{name: a}]\nweb: {listen: '127.0.0.1:0', socket: b.sock, tls_server_config: {cert_file: server.crt, key_file: server.key}}\n")
	stop := runUntil(t, &safeBuffer{}, "--config", conf)
	defer stop()
	c := overSocket(filepath.Join(dir, "b.sock"))
	secure := a.client("")
	secure.Transport.(*http.Transport).DialContext = c.Transport.(*http.Transport).DialContext
	if got := statusOf(t, secure, "https://localhost/api/v2/status", ""); got != 200 {
		t.Errorf("status %d with HTTPS", got)
	}
	if got := statusOf(t, c, "http://localhost/api/v2/status", ""); got != 400 {
		t.Errorf("status %d without HTTPS, want 400", got)
	}
}

func TestSocketErrors(t *testing.T) {
	dir := socketDir(t)
	conf := writeRules(t, dir, "b.yml", "route: {receiver: a}\nreceivers: [{name: a}]\n")
	file := writeRules(t, dir, "file", "precious")
	for path, want := range map[string]string{
		file:                                   "is not a socket",
		filepath.Join(dir, "absent", "b.sock"): "no such file or directory",
		filepath.Join(dir, strings.Repeat("a", 120)): "too long for a socket",
	} {
		var stderr safeBuffer
		if code := runCLI(t.Context(), &stderr, "run", "--storage-path", "", "--listen", "127.0.0.1:0", "--config", conf, "--socket", path); code != 1 || !strings.Contains(stderr.String(), want) {
			t.Errorf("%s: exit code = %d: %s, want %q", path, code, stderr.String(), want)
		}
	}
	if content, err := os.ReadFile(file); err != nil || string(content) != "precious" {
		t.Errorf("file = %q, %v", content, err)
	}
	// Without the TCP address, there is still something to protect.
	if _, err := config.Parse("/b.yml", []byte("web: {listen: '', socket: a, config_file: web.yml}\nroute: {receiver: a}\nreceivers: [{name: a}]\n")); err != nil {
		t.Error(err)
	}
	// A reload cannot move it.
	before, err := config.Parse("/b.yml", []byte("web: {socket: a}\nroute: {receiver: a}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := before.Changed(&config.Config{}); strings.Join(got, " ") != "web.socket" {
		t.Errorf("changed = %v", got)
	}
}
