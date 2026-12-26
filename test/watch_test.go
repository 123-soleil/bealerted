package test

import (
	"testing"

	amlabels "github.com/prometheus/alertmanager/pkg/labels"

	"github.com/bealerted/bealerted/internal/watch"
)

func TestWatchMatches(t *testing.T) {
	a := watch.Alert{Labels: map[string]string{"service": "api", "level": "high"}}
	for text, want := range map[string]bool{
		`service="api", level=~"high|critical"`: true,
		`service="api", level!="high"`:          false,
		`missing=""`:                            true,
		`missing!~".*"`:                         false,
	} {
		ms, err := amlabels.ParseMatchers(text)
		if err != nil {
			t.Fatal(err)
		}
		if got := a.Matches(ms); got != want {
			t.Errorf("%s matched = %v, want %v", text, got, want)
		}
	}
}

func BenchmarkWatchMatches(b *testing.B) {
	a := watch.Alert{Labels: map[string]string{
		"alertname": "HighLatency", "service": "api", "level": "high", "env": "production", "team": "web",
		"cluster": "eu", "region": "west", "namespace": "default", "instance": "node-1", "job": "http",
	}}
	ms, err := amlabels.ParseMatchers(`service="api", level="high"`)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if !a.Matches(ms) {
			b.Fatal("no match")
		}
	}
}
