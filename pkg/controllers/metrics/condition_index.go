/*
Copyright © The ESO Authors

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    https://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package metrics

import (
	"slices"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
)

// conditionIndex records, per resource, the label values of the series
// published to one status condition gauge, grouped by condition and status.
// It lets stale series be removed with an exact DeleteLabelValues instead of
// scanning the gauge with DeletePartialMatch. A gauge is only written through
// SetConditionSeries, DeleteConditionSeries and RemoveResourceMetrics, so the
// two stay in sync.
type conditionIndex struct {
	mu      sync.Mutex
	entries map[resourceKey]map[conditionKey][][]string
}

type resourceKey struct{ namespace, name string }

type conditionKey struct{ condition, status string }

// condIndexes holds the index of each gauge. Each gauge has its own index and
// lock: a controller only writes the gauge of its kind, so the kinds do not
// wait for each other.
var condIndexes sync.Map // *prometheus.GaugeVec -> *conditionIndex

// indexOf returns the index of g. It is created on first use, so a new gauge
// starts with an empty index.
func indexOf(g *prometheus.GaugeVec) *conditionIndex {
	if idx, ok := condIndexes.Load(g); ok {
		return idx.(*conditionIndex)
	}
	idx, _ := condIndexes.LoadOrStore(g, &conditionIndex{entries: map[resourceKey]map[conditionKey][][]string{}})
	return idx.(*conditionIndex)
}

// labelValues returns the values of labels in the gauge's label order.
func labelValues(labels prometheus.Labels) []string {
	names := ConditionMetricLabelNames
	lvs := make([]string, len(names))
	for i, n := range names {
		lvs[i] = labels[n]
	}
	return lvs
}

// SetConditionSeries sets a series and records it in the index. The gauge is
// written under the index lock so a concurrent delete cannot run between the
// write and the record.
func SetConditionSeries(g *prometheus.GaugeVec, labels prometheus.Labels, value float64) {
	rk := resourceKey{namespace: labels["namespace"], name: labels["name"]}
	ck := conditionKey{condition: labels["condition"], status: labels["status"]}
	lvs := labelValues(labels)

	idx := indexOf(g)
	idx.mu.Lock()
	defer idx.mu.Unlock()
	g.With(labels).Set(value)

	byCond := idx.entries[rk]
	if byCond == nil {
		byCond = map[conditionKey][][]string{}
		idx.entries[rk] = byCond
	}
	for _, known := range byCond[ck] {
		if slices.Equal(known, lvs) {
			return
		}
	}
	byCond[ck] = append(byCond[ck], lvs)
}

// DeleteConditionSeries removes every series of the resource with the
// condition and status in baseLabels, whatever its other labels are, as
// DeletePartialMatch(baseLabels) did.
func DeleteConditionSeries(g *prometheus.GaugeVec, baseLabels prometheus.Labels) {
	rk := resourceKey{namespace: baseLabels["namespace"], name: baseLabels["name"]}
	ck := conditionKey{condition: baseLabels["condition"], status: baseLabels["status"]}

	idx := indexOf(g)
	idx.mu.Lock()
	defer idx.mu.Unlock()
	byCond := idx.entries[rk]
	for _, lvs := range byCond[ck] {
		g.DeleteLabelValues(lvs...)
	}
	delete(byCond, ck)
	if len(byCond) == 0 {
		delete(idx.entries, rk)
	}
}

// RemoveResourceMetrics removes every series of a resource from its status
// condition and reconcile duration gauges, as DeletePartialMatch on its name
// and namespace did.
func RemoveResourceMetrics(condition, reconcileDuration *prometheus.GaugeVec, namespace, name string) {
	rk := resourceKey{namespace: namespace, name: name}

	idx := indexOf(condition)
	idx.mu.Lock()
	for _, series := range idx.entries[rk] {
		for _, lvs := range series {
			condition.DeleteLabelValues(lvs...)
		}
	}
	delete(idx.entries, rk)
	idx.mu.Unlock()

	// The reconcile duration is only set with the name and the namespace of the
	// resource, so this is its only series.
	reconcileDuration.Delete(RefineNonConditionMetricLabels(map[string]string{"name": name, "namespace": namespace}))
}
