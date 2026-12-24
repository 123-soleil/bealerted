package ruletest

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/prometheus/prometheus/model/histogram"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
	"github.com/prometheus/prometheus/tsdb/chunks"
	"github.com/prometheus/prometheus/util/annotations"

	"github.com/bealerted/bealerted/internal/datasource"
	"github.com/bealerted/bealerted/internal/remotewrite"
)

// prometheus evaluates PromQL with the engine of Prometheus, on series in memory.
type prometheus struct {
	engine *promql.Engine

	mu     sync.Mutex
	series map[string]*memorySeries
	// limit hides the samples of the test that are in the future, as a rule could not read
	// them. It is in milliseconds.
	limit int64
}

type memorySeries struct {
	labels  labels.Labels
	samples []chunks.Sample
}

func newPrometheus(interval time.Duration) *prometheus {
	return &prometheus{series: map[string]*memorySeries{}, limit: math.MinInt64, engine: promql.NewEngine(promql.EngineOpts{
		MaxSamples: 50_000_000, Timeout: 2 * time.Minute, EnableAtModifier: true, EnableNegativeOffset: true,
		NoStepSubqueryIntervalFn: func(int64) int64 { return interval.Milliseconds() },
		// The rules were already checked: accept the same functions here.
		Parser: parser.NewParser(parser.Options{EnableExperimentalFunctions: true, EnableBinopFillModifiers: true}),
	})}
}

func (p *prometheus) load(list []inputSeries, start time.Time, interval time.Duration) error {
	for _, one := range list {
		at := start
		for _, v := range one.values {
			if !v.Omitted {
				p.add(one.labels, point{at: at.UnixMilli(), value: v.Value, histogram: v.Histogram})
			}
			at = at.Add(interval)
		}
	}
	return nil
}

func (p *prometheus) add(set labels.Labels, sample point) {
	key := string(set.Bytes(nil))
	one := p.series[key]
	if one == nil {
		one = &memorySeries{labels: set}
		p.series[key] = one
	}
	i, exists := slices.BinarySearchFunc(one.samples, sample.at, func(s chunks.Sample, at int64) int { return int(min(max(s.T()-at, -1), 1)) })
	if exists {
		return // The first one wins, as in Prometheus.
	}
	one.samples = slices.Insert(one.samples, i, chunks.Sample(sample))
}

func (p *prometheus) until(at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.limit = at.UnixMilli()
}

// Write adds the results of the rules. The next rules can read them at once.
func (p *prometheus) Write(series ...remotewrite.Series) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, one := range series {
		for _, s := range one.Samples {
			p.add(labels.FromMap(one.Labels), point{at: s.Time.UnixMilli(), value: s.Value})
		}
	}
}

func (p *prometheus) flush() {}

func (p *prometheus) close() error { return p.engine.Close() }

// Query evaluates the expression of a rule.
func (p *prometheus) Query(ctx context.Context, q datasource.Query) (datasource.Result, error) {
	list, err := p.samples(ctx, q.Expr, q.Time)
	if err != nil {
		return datasource.Result{}, err
	}
	result := datasource.Result{Samples: make([]datasource.Sample, len(list))}
	for i, s := range list {
		set := s.labels.Map()
		if s.histogram != nil {
			return datasource.Result{}, datasource.HistogramError(set)
		}
		result.Samples[i] = datasource.Sample{Labels: set, Value: s.value}
	}
	return result, nil
}

func (p *prometheus) samples(ctx context.Context, expr string, at time.Time) ([]sample, error) {
	q, err := p.engine.NewInstantQuery(ctx, p, nil, expr, at)
	if err != nil {
		return nil, err
	}
	defer q.Close()
	result := q.Exec(ctx)
	if result.Err != nil {
		return nil, result.Err
	}
	switch v := result.Value.(type) {
	case promql.Scalar:
		return []sample{{labels: labels.EmptyLabels(), value: v.V}}, nil
	case promql.Vector:
		list := make([]sample, len(v))
		for i, s := range v {
			list[i] = sample{labels: s.Metric.Copy(), value: s.F}
			if s.H != nil {
				list[i].histogram = s.H.Copy()
			}
		}
		return list, nil
	}
	return nil, fmt.Errorf("the result is a %s, want an instant vector or a scalar", result.Value.Type())
}

// Querier implements storage.Queryable.
func (p *prometheus) Querier(mint, maxt int64) (storage.Querier, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return &memoryQuerier{p, mint, min(maxt, p.limit)}, nil
}

type memoryQuerier struct {
	*prometheus
	from, to int64
}

func (q *memoryQuerier) Select(_ context.Context, _ bool, _ *storage.SelectHints, matchers ...*labels.Matcher) storage.SeriesSet {
	q.mu.Lock()
	defer q.mu.Unlock()
	found := &seriesSet{next: -1}
	for _, one := range q.series {
		if slices.ContainsFunc(matchers, func(m *labels.Matcher) bool { return !m.Matches(one.labels.Get(m.Name)) }) {
			continue
		}
		first := sort.Search(len(one.samples), func(i int) bool { return one.samples[i].T() >= q.from })
		last := sort.Search(len(one.samples), func(i int) bool { return one.samples[i].T() > q.to })
		if first < last {
			found.list = append(found.list, newEntry(one.labels, slices.Clone(one.samples[first:last])))
		}
	}
	slices.SortFunc(found.list, func(a, b storage.Series) int { return labels.Compare(a.Labels(), b.Labels()) })
	return found
}

// newEntry copies the histograms at each reading: the engine changes them.
func newEntry(set labels.Labels, samples chunks.SampleSlice) storage.Series {
	return &storage.SeriesEntry{Lset: set, SampleIteratorFn: func(chunkenc.Iterator) chunkenc.Iterator {
		return storage.NewListSeriesIteratorWithCopy(samples)
	}}
}

func (*memoryQuerier) LabelValues(context.Context, string, *storage.LabelHints, ...*labels.Matcher) ([]string, annotations.Annotations, error) {
	return nil, nil, nil
}

func (*memoryQuerier) LabelNames(context.Context, *storage.LabelHints, ...*labels.Matcher) ([]string, annotations.Annotations, error) {
	return nil, nil, nil
}

func (*memoryQuerier) Close() error { return nil }

type seriesSet struct {
	list []storage.Series
	next int
}

func (s *seriesSet) Next() bool                      { s.next++; return s.next < len(s.list) }
func (s *seriesSet) At() storage.Series              { return s.list[s.next] }
func (*seriesSet) Err() error                        { return nil }
func (*seriesSet) Warnings() annotations.Annotations { return nil }

// point implements chunks.Sample.
type point struct {
	at        int64
	value     float64
	histogram *histogram.FloatHistogram
}

func (s point) T() int64                      { return s.at }
func (point) ST() int64                       { return 0 }
func (s point) F() float64                    { return s.value }
func (point) H() *histogram.Histogram         { return nil }
func (s point) FH() *histogram.FloatHistogram { return s.histogram }
func (s point) Type() chunkenc.ValueType {
	if s.histogram != nil {
		return chunkenc.ValFloatHistogram
	}
	return chunkenc.ValFloat
}

func (s point) Copy() chunks.Sample {
	if s.histogram != nil {
		s.histogram = s.histogram.Copy()
	}
	return s
}
