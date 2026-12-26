package action

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"

	"github.com/bealerted/bealerted/internal/httpclient"
)

const (
	// maxOutput is what is kept of the output of a command: its end.
	maxOutput = 4 << 10
	// grace is what a command has to stop by itself, after its timeout.
	grace = 5 * time.Second
)

// Results of a run.
const (
	Running = "running"
	Success = "success"
	Failed  = "failed"
	// Lost is the result of a run that may have worked.
	Lost = "unknown"
	// Trial is the one of an action that only tells what it would run.
	Trial = "trial"
	// Refused is not a run: someone did not want it.
	Refused = "refused"
)

// outcome is how a run ended.
type outcome struct{ result, detail, output string }

// input tells a command, or a server, why it runs.
type input struct {
	Action  string       `json:"action"`
	Time    time.Time    `json:"time"`
	Alerts  []inputAlert `json:"alerts"`
	Queries []inputQuery `json:"queries"`
}

type inputAlert struct {
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	StartsAt    time.Time         `json:"startsAt"`
}

type inputQuery struct {
	Query  string        `json:"query"`
	Series []inputSeries `json:"series"`
}

type inputSeries struct {
	Labels map[string]string `json:"labels"`
	// Value is a text, as in the API of Prometheus: it can be NaN.
	Value string `json:"value"`
}

// find returns the path of a program.
func find(name string) (string, error) {
	path, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("the program %q cannot be run: %w", name, errors.Unwrap(err))
	}
	return path, nil
}

// execute runs an action until its end. It never lasts much longer than its timeout.
func (a *Action) execute(client *httpclient.Client, in input) outcome {
	body, err := json.Marshal(in)
	if err != nil {
		return outcome{Failed, err.Error(), ""}
	}
	if a.Request != nil {
		return a.Request.send(client, body)
	}
	return a.command(body)
}

func (a *Action) command(in []byte) outcome {
	path, err := find(a.Command[0])
	if err != nil {
		return outcome{Failed, err.Error(), ""}
	}
	ctx, cancel := context.WithTimeout(context.Background(), a.Timeout)
	defer cancel()
	output := &tail{}
	command := exec.CommandContext(ctx, path, a.Command[1:]...) //nolint:gosec // It is the purpose of the program: only its configuration chooses.
	command.Dir, command.Stdin, command.Stdout, command.Stderr = a.Directory, bytes.NewReader(in), output, output
	// The environment of ba-action may have secrets.
	command.Env = []string{"BA_ACTION=" + a.Name}
	for _, name := range []string{"PATH", "HOME", "USER", "LANG", "TZ"} {
		if value, exists := os.LookupEnv(name); exists {
			command.Env = append(command.Env, name+"="+value)
		}
	}
	// It has its own group, to stop what it started too.
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error { return syscall.Kill(-command.Process.Pid, syscall.SIGTERM) }
	command.WaitDelay = grace
	err = command.Run()
	if err == nil || errors.Is(err, exec.ErrWaitDelay) { // A program that it left behind still has its output.
		return outcome{Success, "exit code 0", output.text()}
	}
	late := ctx.Err() != nil
	if late && command.Process != nil {
		stopGroup(ctx, command.Process.Pid)
	}
	text := output.text()
	if late {
		return outcome{Failed, fmt.Sprintf("stopped after %s: it was not over", a.Timeout), text}
	}
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
		return outcome{Failed, exit.String(), text}
	}
	return outcome{Failed, err.Error(), text}
}

// stopGroup waits for the programs that received the first signal, then kills those that ignored it.
func stopGroup(ctx context.Context, group int) {
	limit, _ := ctx.Deadline()
	for time.Now().Before(limit.Add(grace)) {
		if syscall.Kill(-group, 0) != nil { // They are all over.
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = syscall.Kill(-group, syscall.SIGKILL)
}

// tail keeps the end of what it receives.
type tail struct {
	kept []byte
	cut  bool
}

// Write implements io.Writer.
func (t *tail) Write(data []byte) (int, error) {
	t.kept = append(t.kept, data...)
	if more := len(t.kept) - maxOutput; more > 0 {
		t.kept, t.cut = append([]byte{}, t.kept[more:]...), true
	}
	return len(data), nil
}

func (t *tail) text() string {
	text := strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(string(t.kept), ""))
	if text = strings.TrimSpace(text); t.cut {
		text = "…" + text
	}
	return text
}

func (r *Request) send(client *httpclient.Client, body []byte) outcome {
	// Once there is a connection, nobody knows what the server received.
	var connected atomic.Bool
	ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }})
	request := httpclient.Request{Method: r.Method, ContentType: "application/json", Body: body, NoBody: true, Once: true}
	if r.Body != nil {
		request.Body = []byte(*r.Body)
	}
	if r.Method == http.MethodGet {
		request.Body, request.ContentType = nil, ""
	}
	response, err := client.Do(ctx, request)
	switch {
	case err != nil && connected.Load():
		return outcome{Lost, "the server may have received it: " + err.Error(), ""}
	case err != nil:
		return outcome{Failed, err.Error(), ""}
	case response.StatusCode/100 == 2:
		return outcome{Success, "HTTP status " + response.Status, ""}
	case response.StatusCode/100 == 3:
		return outcome{Failed, "it redirects to another address: use the final one", ""}
	case response.StatusCode == http.StatusBadGateway || response.StatusCode == http.StatusGatewayTimeout: // A proxy waited for it.
		return outcome{Lost, "HTTP status " + response.Status, ""}
	}
	// The answer may repeat a secret: only its status is told.
	return outcome{Failed, "HTTP status " + response.Status, ""}
}
