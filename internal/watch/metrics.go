package watch

import "github.com/prometheus/client_golang/prometheus"

// metrics tells how the reads go.
type metrics struct {
	*Watcher
	up, read, failed, alerts *prometheus.Desc
}

// Metrics returns the metrics of the servers. Their names start with the prefix.
func (w *Watcher) Metrics(prefix string) prometheus.Collector {
	desc := func(name, help string) *prometheus.Desc {
		return prometheus.NewDesc(prefix+name, help, []string{"server"}, nil)
	}
	return metrics{
		w,
		desc("server_up", "Whether the server answered to the last request."),
		desc("server_last_success_timestamp_seconds", "When the alerts of the server were read. Zero if they never were."),
		desc("server_failures_total", "Reads of the alerts of the server that failed."),
		desc("server_alerts", "Alerts of the server, muted ones included."),
	}
}

// Describe implements prometheus.Collector.
func (m metrics) Describe(descs chan<- *prometheus.Desc) {
	for _, desc := range []*prometheus.Desc{m.up, m.read, m.failed, m.alerts} {
		descs <- desc
	}
}

// Collect implements prometheus.Collector.
func (m metrics) Collect(values chan<- prometheus.Metric) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sources {
		r := &s.result
		send := func(desc *prometheus.Desc, kind prometheus.ValueType, value float64) {
			values <- prometheus.MustNewConstMetric(desc, kind, value, s.server.Name)
		}
		var up, read float64
		if r.state() == "up" {
			up = 1
		}
		if !r.readAt.IsZero() {
			read = float64(r.readAt.UnixMilli()) / 1000
		}
		send(m.up, prometheus.GaugeValue, up)
		send(m.read, prometheus.GaugeValue, read)
		send(m.failed, prometheus.CounterValue, float64(r.failures))
		send(m.alerts, prometheus.GaugeValue, float64(len(r.alerts)))
	}
}
