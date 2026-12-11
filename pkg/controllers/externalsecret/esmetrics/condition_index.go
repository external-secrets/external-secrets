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

package esmetrics

import (
	"slices"
	"sync"

	"github.com/prometheus/client_golang/prometheus"

	ctrlmetrics "github.com/external-secrets/external-secrets/pkg/controllers/metrics"
)

// conditionIndex records, per ExternalSecret, the label values of the series
// published to the status condition gauge, grouped by condition and status.
// It lets stale series be removed with an exact DeleteLabelValues instead of
// scanning the gauge with DeletePartialMatch. The gauge is only written through
// setConditionSeries and deleteConditionSeries, so the two stay in sync. SetUpMetrics
// creates a new index together with the gauge, so they always start empty together.
type conditionIndex struct {
	mu      sync.Mutex
	entries map[esKey]map[conditionKey][][]string
}

type esKey struct{ namespace, name string }

type conditionKey struct{ condition, status string }

var condIndex = newConditionIndex()

func newConditionIndex() *conditionIndex {
	return &conditionIndex{entries: map[esKey]map[conditionKey][][]string{}}
}

// labelValues returns the values of labels in the gauge's label order.
func labelValues(labels prometheus.Labels) []string {
	names := ctrlmetrics.ConditionMetricLabelNames
	lvs := make([]string, len(names))
	for i, n := range names {
		lvs[i] = labels[n]
	}
	return lvs
}

// setConditionSeries sets a series and records it in the index. The gauge is
// written under the index lock so a concurrent delete cannot run between the
// write and the record.
func setConditionSeries(g *prometheus.GaugeVec, labels prometheus.Labels, value float64) {
	ek := esKey{namespace: labels["namespace"], name: labels["name"]}
	ck := conditionKey{condition: labels["condition"], status: labels["status"]}
	lvs := labelValues(labels)

	condIndex.mu.Lock()
	defer condIndex.mu.Unlock()
	g.With(labels).Set(value)

	byCond := condIndex.entries[ek]
	if byCond == nil {
		byCond = map[conditionKey][][]string{}
		condIndex.entries[ek] = byCond
	}
	for _, known := range byCond[ck] {
		if slices.Equal(known, lvs) {
			return
		}
	}
	byCond[ck] = append(byCond[ck], lvs)
}

// deleteConditionSeries removes every series of the ExternalSecret with the
// condition and status in baseLabels, whatever its other labels are, as
// DeletePartialMatch(baseLabels) did.
func deleteConditionSeries(g *prometheus.GaugeVec, baseLabels prometheus.Labels) {
	ek := esKey{namespace: baseLabels["namespace"], name: baseLabels["name"]}
	ck := conditionKey{condition: baseLabels["condition"], status: baseLabels["status"]}

	condIndex.mu.Lock()
	defer condIndex.mu.Unlock()
	byCond := condIndex.entries[ek]
	for _, lvs := range byCond[ck] {
		g.DeleteLabelValues(lvs...)
	}
	delete(byCond, ck)
	if len(byCond) == 0 {
		delete(condIndex.entries, ek)
	}
}
