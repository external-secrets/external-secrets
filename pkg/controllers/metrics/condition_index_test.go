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
	"fmt"
	"math/rand"
	"sync"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// TestConcurrentUpdatesKeepIndexAndGaugeInSync checks, under -race, that the
// index describes exactly the series in the gauge after parallel updates.
func TestConcurrentUpdatesKeepIndexAndGaugeInSync(t *testing.T) {
	for _, extended := range []bool{false, true} {
		t.Run(fmt.Sprintf("extendedLabels=%v", extended), func(t *testing.T) {
			setUpLabels(t, extended)
			condition := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "condition"}, ConditionMetricLabelNames)
			duration := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "duration"}, NonConditionMetricLabelNames)

			var wg sync.WaitGroup
			for w := range 50 {
				wg.Go(func() { updateRandomly(condition, duration, w) })
			}
			wg.Wait()

			assertIndexMatchesGauge(t, condition)
		})
	}
}

// updateRandomly sets and deletes random series as one worker. Workers 0 to
// 39 own their resource, workers 40 to 49 share a few.
func updateRandomly(condition, duration *prometheus.GaugeVec, w int) {
	versions := []string{"", "1.0", "2.0"}
	statuses := []string{"True", "False"}
	r := rand.New(rand.NewSource(int64(w)))
	for range 1500 {
		name := fmt.Sprintf("es-%d", w)
		if w >= 40 {
			name = fmt.Sprintf("shared-%d", r.Intn(3))
		}
		labels := RefineConditionMetricLabels(map[string]string{
			"name": name, "namespace": "ns", "condition": "Ready", "status": statuses[r.Intn(len(statuses))],
			"app.kubernetes.io/version": versions[r.Intn(len(versions))],
		})
		switch r.Intn(10) {
		case 0:
			RemoveResourceMetrics(condition, duration, "ns", name)
		case 1, 2, 3:
			DeleteConditionSeries(condition, labels)
		default:
			SetConditionSeries(condition, labels, 1)
		}
	}
}

// TestRemoveResourceMetrics checks that a removal takes every series of the
// resource, whatever their labels, and nothing of another resource or gauge.
func TestRemoveResourceMetrics(t *testing.T) {
	setUpLabels(t, true)
	condition := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "condition"}, ConditionMetricLabelNames)
	otherKind := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "other_kind"}, ConditionMetricLabelNames)
	duration := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "duration"}, NonConditionMetricLabelNames)

	for _, name := range []string{"removed", "kept"} {
		for _, version := range []string{"1.0", "2.0"} {
			for _, status := range []string{"True", "False"} {
				labels := RefineConditionMetricLabels(map[string]string{
					"name": name, "namespace": "ns", "condition": "Ready", "status": status,
					"app.kubernetes.io/version": version,
				})
				SetConditionSeries(condition, labels, 1)
				SetConditionSeries(otherKind, labels, 1)
			}
		}
		duration.With(RefineNonConditionMetricLabels(map[string]string{"name": name, "namespace": "ns"})).Set(1)
	}

	RemoveResourceMetrics(condition, duration, "ns", "removed")

	// A resource has 2 versions x 2 statuses = 4 series in a condition gauge,
	// and 1 series in the duration gauge.
	for _, tc := range []struct {
		name  string
		gauge *prometheus.GaugeVec
		want  int
	}{
		{"condition", condition, 4},
		{"other kind", otherKind, 8},
		{"duration", duration, 1},
	} {
		if got := testutil.CollectAndCount(tc.gauge); got != tc.want {
			t.Errorf("%s gauge has %d series, want %d", tc.name, got, tc.want)
		}
	}
	assertIndexMatchesGauge(t, condition)
	assertIndexMatchesGauge(t, otherKind)
}

// assertIndexMatchesGauge requires every indexed series to be in the gauge and
// the other way round. It empties the gauge: a series is looked up by deleting
// it, because a read with WithLabelValues would create it.
func assertIndexMatchesGauge(t *testing.T, g *prometheus.GaugeVec) {
	t.Helper()
	for _, byCond := range indexOf(g).entries {
		for _, sets := range byCond {
			for _, lvs := range sets {
				if !g.DeleteLabelValues(lvs...) {
					t.Fatalf("index has a series that is not in the gauge: %v", lvs)
				}
			}
		}
	}
	if n := testutil.CollectAndCount(g); n != 0 {
		t.Fatalf("gauge has %d series that are not in the index", n)
	}
}

// setUpLabels resets the label tables, which SetUpLabelNames only extends, so
// tests can switch the extended labels setting in any order.
func setUpLabels(t *testing.T, extended bool) {
	t.Helper()
	reset := func() {
		clear(ConditionMetricLabels)
		clear(NonConditionMetricLabels)
	}
	reset()
	t.Cleanup(reset)
	SetUpLabelNames(extended)
}
