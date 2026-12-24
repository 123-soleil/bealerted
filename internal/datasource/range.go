package datasource

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"strconv"
	"sync"
	"time"
)

// logQueries is the number of simultaneous queries of a range of logs.
const logQueries = 4

// QueryRange evaluates an expression at count times: the time of the query, then one at
// each interval. It returns the result of each time. As for Query, an error means that
// they are unknown.
func (c *Client) QueryRange(ctx context.Context, q Query, count int) ([]Result, error) {
	read := c.queryRange
	if c.config.Type.Logs() {
		read = c.queryLogs
	}
	results, err := read(ctx, q, count)
	if err != nil {
		return nil, fmt.Errorf("data source %q: %w", c.config.Name, err)
	}
	return results, nil
}

func (c *Client) queryRange(ctx context.Context, q Query, count int) ([]Result, error) {
	form := url.Values{}
	maps.Copy(form, q.Params)
	form.Set("query", q.Expr)
	form.Set("start", timestamp(q.Time))
	form.Set("end", timestamp(q.Time.Add(time.Duration(count-1)*q.Interval)))
	form.Set("step", strconv.FormatFloat(q.Interval.Seconds(), 'f', -1, 64))
	if c.config.Type == VictoriaMetrics {
		// Otherwise it moves the start and the end, and its cache may miss the series that
		// were just written.
		form.Set("nocache", "1")
	}
	body, err := c.post(ctx, "/api/v1/query_range", form, q)
	if err != nil {
		return nil, err
	}
	parsed, err := decode(body)
	if err != nil {
		return nil, err
	}
	if parsed.Data.ResultType != "matrix" {
		return nil, fmt.Errorf("unexpected result type %q, want a matrix", parsed.Data.ResultType)
	}
	var series []struct {
		Metric     map[string]string `json:"metric"`
		Values     []point           `json:"values"`
		Histograms json.RawMessage   `json:"histograms"`
	}
	if err := json.Unmarshal(parsed.Data.Result, &series); err != nil {
		return nil, fmt.Errorf("invalid response: %w", err)
	}
	results := make([]Result, count)
	for i := range results {
		results[i].Partial = parsed.IsPartial
	}
	results[0].Warnings = parsed.Warnings
	for _, s := range series {
		if s.Histograms != nil {
			return nil, histogramError(s.Metric)
		}
		for _, p := range s.Values {
			since := p.at.Sub(q.Time)
			i := int(since / q.Interval)
			if since < 0 || since%q.Interval != 0 || i >= count {
				return nil, fmt.Errorf("the server gives a value at %s, which was not asked", timestamp(p.at))
			}
			// Each one is changed separately.
			labels := maps.Clone(s.Metric)
			if labels == nil {
				labels = map[string]string{}
			}
			results[i].Samples = append(results[i].Samples, Sample{Labels: labels, Value: float64(p.value)})
		}
	}
	return results, nil
}

// queryLogs sends a query for each time. The range queries of VictoriaLogs do not give the
// same results: they refuse time filters, and have nothing for the intervals without logs.
func (c *Client) queryLogs(ctx context.Context, q Query, count int) ([]Result, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results, errs := make([]Result, count), make([]error, count)
	slots := make(chan struct{}, logQueries)
	var wg sync.WaitGroup
	for i := range count {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			if ctx.Err() != nil {
				return
			}
			at := q
			at.Time = q.Time.Add(time.Duration(i) * q.Interval)
			if results[i], errs[i] = c.query(ctx, at); errs[i] != nil {
				cancel()
			}
		})
	}
	wg.Wait()
	// The first failure cancels the other queries: it is the useful one.
	var failure error
	for _, err := range errs {
		if err != nil && (failure == nil || errors.Is(failure, context.Canceled)) {
			failure = err
		}
	}
	if failure == nil {
		failure = ctx.Err()
	}
	return results, failure
}
