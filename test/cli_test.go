package test

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/123-soleil/bealerted/internal/cli"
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
		{name: "no argument", wantCode: 2, wantUsage: true},
		{name: "unknown command", args: []string{"unknown"}, wantCode: 2, wantUsage: true},
		{name: "extra argument", args: []string{"version", "x"}, wantCode: 2, wantUsage: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer

			code := cli.Run(tt.args, "1.2.3", &stdout, &stderr)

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

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) {
	return 0, errors.New("write failed")
}

func TestCLIVersionWriteError(t *testing.T) {
	if code := cli.Run([]string{"version"}, "1.2.3", failingWriter{}, io.Discard); code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
}
