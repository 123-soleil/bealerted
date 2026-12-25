package test

import (
	"bytes"
	"context"
	"encoding/pem"
	"errors"
	"io"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/bealerted/bealerted/internal/cli"
)

func TestCLI(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string
		wantUsage  bool
	}{
		{name: "version", args: []string{"version"}, wantStdout: "bealerted 1.2.3\n"},
		{name: "version option", args: []string{"--version"}, wantStdout: "bealerted 1.2.3\n"},
		{name: "version of a command", args: []string{"check", "--version"}, wantCode: 2, wantUsage: true},
		{name: "no argument", wantCode: 2, wantUsage: true},
		{name: "unknown command", args: []string{"unknown"}, wantCode: 2, wantUsage: true},
		{name: "extra argument", args: []string{"version", "x"}, wantCode: 2, wantUsage: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer

			code := cli.Run(context.Background(), tt.args, "1.2.3", &stdout, &stderr)

			if code != tt.wantCode {
				t.Errorf("exit code = %d, want %d", code, tt.wantCode)
			}
			if stdout.String() != tt.wantStdout {
				t.Errorf("stdout = %q, want %q", stdout.String(), tt.wantStdout)
			}
			if got := strings.Contains(stderr.String(), "Usage"); got != tt.wantUsage {
				t.Errorf("usage shown = %t, want %t (stderr = %q)", got, tt.wantUsage, stderr.String())
			}
		})
	}
}

func runCLI(ctx context.Context, stderr io.Writer, args ...string) int {
	return cli.Run(ctx, args, "", io.Discard, stderr)
}

// TestCLIBuild checks the version of a real program, with and without the one of the Makefile.
func TestCLIBuild(t *testing.T) {
	for name, tt := range map[string]struct {
		flags []string
		want  string
	}{
		"make":       {[]string{"-ldflags", "-X main.version=1.2.3"}, `^bealerted 1\.2\.3\n$`},
		"no version": {[]string{"-buildvcs=false"}, `^bealerted dev\n$`},
		"commit":     {[]string{"-buildvcs=auto"}, `^bealerted (dev|\d+\.\d+\.\d+.*)\n$`}, // The code may be without git.
	} {
		t.Run(name, func(t *testing.T) {
			program := filepath.Join(t.TempDir(), "bealerted")
			if output, err := exec.Command("go", append(append([]string{"build", "-o", program}, tt.flags...), "../cmd/bealerted")...).CombinedOutput(); err != nil { //nolint:gosec // Fixed arguments.
				t.Fatalf("%v: %s", err, output)
			}
			output, err := exec.Command(program, "--version").Output() //nolint:gosec // The program above.
			if err != nil || !regexp.MustCompile(tt.want).Match(output) {
				t.Errorf("version = %q, %v, want %s", output, err, tt.want)
			}
		})
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) {
	return 0, errors.New("write failed")
}

func TestCLIVersionWriteError(t *testing.T) {
	if code := cli.Run(context.Background(), []string{"version"}, "1.2.3", failingWriter{}, io.Discard); code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
}

func TestCLICheck(t *testing.T) {
	dir := t.TempDir()
	good := writeRules(t, dir, "good.yml", inRule("alert: A", "expr: up == 0"))
	bad := writeRules(t, dir, "bad.yml", inRule("alert: A", "expr: sum("))

	t.Run("valid", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		if code := cli.Run(context.Background(), []string{"check", good}, "", &stdout, &stderr); code != 0 {
			t.Errorf("exit code = %d, want 0", code)
		}
		if want := good + ": valid, groups: 1, rules: 1\n"; stdout.String() != want {
			t.Errorf("stdout = %q, want %q", stdout.String(), want)
		}
		if stderr.Len() > 0 {
			t.Errorf("stderr = %q, want nothing", stderr.String())
		}
	})
	t.Run("invalid", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		if code := cli.Run(context.Background(), []string{"check", good, bad}, "", &stdout, &stderr); code != 1 {
			t.Errorf("exit code = %d, want 1", code)
		}
		if !strings.Contains(stdout.String(), good) || strings.Contains(stdout.String(), bad) {
			t.Errorf("stdout = %q, want only the valid file", stdout.String())
		}
		if !strings.Contains(stderr.String(), bad+":5:15:") {
			t.Errorf("stderr = %q, want the position of the error", stderr.String())
		}
	})
	t.Run("no file", func(t *testing.T) {
		var stderr bytes.Buffer
		if code := cli.Run(context.Background(), []string{"check"}, "", io.Discard, &stderr); code != 2 {
			t.Errorf("exit code = %d, want 2", code)
		}
		if !strings.Contains(stderr.String(), "Usage") {
			t.Errorf("stderr = %q, want the usage", stderr.String())
		}
	})
	t.Run("configuration", func(t *testing.T) {
		config := writeRules(t, dir, "config.yml", inSource())
		metricsql := writeRules(t, dir, "metricsql.yml", inRule("alert: A", "expr: rate(errors_total) > 0"))
		if code := cli.Run(context.Background(), []string{"check", metricsql}, "", io.Discard, io.Discard); code != 0 {
			t.Errorf("without a configuration: exit code = %d, want 0", code)
		}
		var stdout, stderr bytes.Buffer
		if code := cli.Run(context.Background(), []string{"check", "--config", config, metricsql}, "", &stdout, &stderr); code != 1 {
			t.Errorf("MetricsQL for Prometheus: exit code = %d, want 1", code)
		}
		if want := config + ": valid, data sources: 1, Alertmanagers: 0\n"; stdout.String() != want {
			t.Errorf("stdout = %q, want %q", stdout.String(), want)
		}
		if !strings.Contains(stderr.String(), "invalid expr") {
			t.Errorf("stderr = %q", stderr.String())
		}
		if code := cli.Run(context.Background(), []string{"check", "--config", config}, "", io.Discard, io.Discard); code != 0 {
			t.Errorf("configuration alone: exit code = %d, want 0", code)
		}
		if code := cli.Run(context.Background(), []string{"check", "--config", config}, "", failingWriter{}, io.Discard); code != 1 {
			t.Errorf("write error: exit code = %d, want 1", code)
		}
		if code := cli.Run(context.Background(), []string{"check", "--config", bad, good}, "", io.Discard, io.Discard); code != 1 {
			t.Errorf("invalid configuration: exit code = %d, want 1", code)
		}
		if code := cli.Run(context.Background(), []string{"check", "--foo", good}, "", io.Discard, io.Discard); code != 2 {
			t.Errorf("unknown option: exit code = %d, want 2", code)
		}
	})
	t.Run("write error", func(t *testing.T) {
		if code := cli.Run(context.Background(), []string{"check", good}, "", failingWriter{}, io.Discard); code != 1 {
			t.Errorf("exit code = %d, want 1", code)
		}
	})
}

// What run would refuse must not be valid.
func TestCLICheckFiles(t *testing.T) {
	dir := t.TempDir()
	const receiver = "route: {receiver: a}\nreceivers: [{name: a, webhook_configs: [{url: 'http://a', http_config: {tls_config: {ca_file: CA}}}]}]\n"
	certificate := httptest.NewTLSServer(nil)
	defer certificate.Close()
	writeRules(t, dir, "ca.pem", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate.Certificate().Raw})))
	writeRules(t, dir, "token", "secret")
	for name, tt := range map[string]struct{ text, want string }{
		"valid":         {strings.Replace(receiver, "CA", "ca.pem", 1) + "cluster: {peers: ['http://b'], token_file: token, tls: {ca_file: ca.pem}}\n", ""},
		"channel":       {strings.Replace(receiver, "CA", "absent.pem", 1), "absent.pem"},
		"token":         {"cluster: {peers: ['http://b'], token_file: absent}\n", "absent"},
		"certificate":   {"cluster: {peers: ['http://b'], tls: {ca_file: absent.pem}}\n", "absent.pem"},
		"notifications": {"cluster: {peers: ['http://b']}\nlog_notifications: true\n", "a cluster cannot be used with --log-notifications"},
	} {
		var stderr bytes.Buffer
		code := cli.Run(context.Background(), []string{"check", "--config", writeRules(t, dir, "c.yml", tt.text)}, "", io.Discard, &stderr)
		if (code == 0) != (tt.want == "") || !strings.Contains(stderr.String(), tt.want) {
			t.Errorf("%s: exit code = %d, stderr = %s", name, code, &stderr)
		}
	}
}
