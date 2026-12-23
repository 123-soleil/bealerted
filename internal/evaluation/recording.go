package evaluation

import (
	"fmt"
	"maps"
	"time"

	"github.com/bealerted/bealerted/internal/datasource"
	"github.com/bealerted/bealerted/internal/remotewrite"
	"github.com/bealerted/bealerted/internal/rules"
)

// RecordingRule evaluates a recording rule. Evaluations must not overlap.
type RecordingRule struct {
	rule   rules.Rule
	labels map[string]string
	limit  int
	// last are the labels of the series of the last evaluation.
	last   map[string]map[string]string
	lastAt time.Time
}

// NewRecordingRule returns a rule of a group.
func NewRecordingRule(group *rules.Group, rule rules.Rule) *RecordingRule {
	r := &RecordingRule{rule: rule, labels: map[string]string{}}
	maps.Copy(r.labels, group.Labels)
	maps.Copy(r.labels, rule.Labels)
	if group.Limit != nil {
		r.limit = *group.Limit
	}
	return r
}

// Eval returns the series to write for the result of the expression at the given
// time. Those that do not exist anymore are marked as stale, unless the result is
// partial.
func (r *RecordingRule) Eval(at time.Time, result datasource.Result) ([]remotewrite.Series, error) {
	if count := len(result.Samples); r.limit > 0 && count > r.limit {
		return nil, fmt.Errorf("the rule gives %d series, more than the limit of %d", count, r.limit)
	}
	current := make(map[string]map[string]string, len(result.Samples))
	series := make([]remotewrite.Series, 0, len(result.Samples))
	for _, sample := range result.Samples {
		labels := mergeLabels(sample.Labels, r.labels)
		labels["__name__"] = r.rule.Record
		key := labelsKey(labels)
		if _, ok := current[key]; ok {
			return nil, fmt.Errorf("several series give the same series %v: they only differ by a label that is removed or replaced", labels)
		}
		current[key] = labels
		series = append(series, remotewrite.Series{Labels: labels, Samples: []remotewrite.Sample{{Time: at, Value: sample.Value}}})
	}
	for key, labels := range r.last {
		if _, ok := current[key]; ok {
			continue
		}
		if result.Partial {
			current[key] = labels
			continue
		}
		series = append(series, remotewrite.Series{Labels: labels, Samples: []remotewrite.Sample{{Time: at, Value: remotewrite.Stale}}})
	}
	r.last, r.lastAt = current, at
	return series, nil
}

// end returns the end of the series of the last evaluation, for a rule that does not
// exist anymore.
func (r *RecordingRule) end() []remotewrite.Series {
	series := make([]remotewrite.Series, 0, len(r.last))
	// Just after the last value: another rule may write the same series.
	at := r.lastAt.Add(time.Millisecond)
	for _, labels := range r.last {
		series = append(series, remotewrite.Series{Labels: labels, Samples: []remotewrite.Sample{{Time: at, Value: remotewrite.Stale}}})
	}
	r.last = nil
	return series
}
