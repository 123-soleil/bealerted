package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

type serverStatus struct {
	Version       string
	Rules         bool
	Notifications bool
	StartedAt     time.Time
	ReloadedAt    time.Time
	ReloadFailed  bool
	Receivers     []struct {
		Name     string
		Channels []struct{ Name, State, LastError string }
	}
	Alertmanagers, RemoteWrite []struct {
		Name    string
		Failing bool
	}
	Discoveries []struct{ Name, Error string }
	Storage     []struct {
		Name  string
		Saved bool
	}
	Cluster *struct {
		Ready    bool
		Position int
		Peers    []struct {
			Address string
			Running bool
		}
	}
}

type sourceStatus struct {
	Name, State, LastError string
	Discovery              *struct{ Error string }
}

func status(ctx context.Context, c *call) (int, bool) {
	output := c.choice("output", "text", "json")
	args, err := c.parse()
	if err == nil && len(args) > 0 {
		err = errors.New("status has no argument")
	}
	if err != nil {
		return c.wrong(err)
	}
	server, err := c.client()
	if err != nil {
		return c.wrong(err)
	}
	var answers struct {
		Status      json.RawMessage `json:"status"`
		Datasources json.RawMessage `json:"datasources"`
	}
	for path, target := range map[string]*json.RawMessage{"status": &answers.Status, "datasources": &answers.Datasources} {
		if err := server.Get(ctx, "/api/bealerted/v1/"+path, nil, target); err != nil {
			return c.fail(notBealerted(err))
		}
	}
	var s serverStatus
	var sources []sourceStatus
	if err := errors.Join(json.Unmarshal(answers.Status, &s), json.Unmarshal(answers.Datasources, &sources)); err != nil {
		return c.fail(fmt.Errorf("this server has another version than ba-tool: %w", err))
	}
	lines, problems := c.describe(s, sources)
	if *output == "json" {
		if code, _ := c.json(answers); code != 0 {
			return code, true
		}
	} else {
		for _, line := range append(lines, problems...) {
			c.line("%s", line)
		}
	}
	if len(problems) > 0 {
		return 1, true
	}
	return 0, true
}

// describe returns what works, then what does not.
func (c *call) describe(s serverStatus, sources []sourceStatus) (lines, problems []string) {
	add := func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	problem := func(format string, args ...any) {
		problems = append(problems, "problem: "+fmt.Sprintf(format, args...))
	}
	add("bealerted %s, started %s ago", s.Version, short(c.now.Sub(s.StartedAt)))
	add("configuration: loaded %s ago", short(c.now.Sub(s.ReloadedAt)))
	if s.ReloadFailed {
		problem("the last reload of the configuration failed: see the logs, or ba-tool check")
	}
	if s.Rules {
		up := 0
		for _, one := range sources {
			switch one.State {
			case "up":
				up++
			case "down":
				problem("the data source %s is down: %s", one.Name, one.LastError)
			}
			if one.Discovery != nil && one.Discovery.Error != "" {
				problem("the discovery of the data source %s fails: %s", one.Name, one.Discovery.Error)
			}
		}
		add("data sources: %d of %d up", up, len(sources))
	}
	for _, d := range s.Discoveries {
		if d.Error != "" {
			problem("the discovery of the Alertmanagers of %s fails: %s", d.Name, d.Error)
		}
	}
	if s.Notifications {
		channels, failed := 0, 0
		for _, r := range s.Receivers {
			for _, one := range r.Channels {
				if channels++; one.State == "error" {
					failed++
					problem("the channel %s of the receiver %s fails: %s", one.Name, r.Name, one.LastError)
				}
			}
		}
		add("channels: %d, %d in error", channels, failed)
	}
	for _, one := range s.Alertmanagers {
		if one.Failing {
			problem("the alerts are not sent to the Alertmanager %s: see the logs", one.Name)
		}
	}
	for _, one := range s.RemoteWrite {
		if one.Failing {
			problem("the series are not written to the remote_write %s: see the logs", one.Name)
		}
	}
	for _, f := range s.Storage {
		if !f.Saved {
			problem("the file %s of the storage cannot be written", f.Name)
		}
	}
	if s.Cluster != nil {
		running := 0
		for _, p := range s.Cluster.Peers {
			if p.Running {
				running++
			} else {
				problem("the instance %s of the cluster does not answer", p.Address)
			}
		}
		add("cluster: %d of %d other instances running, position %d", running, len(s.Cluster.Peers), s.Cluster.Position)
		if !s.Cluster.Ready {
			add("cluster: not ready yet")
		}
	}
	return lines, problems
}
