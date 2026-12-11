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
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	v1 "k8s.io/api/core/v1"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	ctrlmetrics "github.com/external-secrets/external-secrets/pkg/controllers/metrics"
)

// TestConcurrentUpdatesKeepIndexAndGaugeInSync checks, under -race, that the
// index describes exactly the series in the gauge after parallel updates.
func TestConcurrentUpdatesKeepIndexAndGaugeInSync(t *testing.T) {
	for _, extended := range []bool{false, true} {
		t.Run(fmt.Sprintf("extendedLabels=%v", extended), func(t *testing.T) {
			g := newTestGauge("conc", extended)

			var wg sync.WaitGroup
			for w := range 50 {
				wg.Go(func() { updateRandomly(w) })
			}
			wg.Wait()

			assertIndexMatchesGauge(t, g)
		})
	}
}

// updateRandomly applies random condition updates as one worker. Workers 0 to
// 39 own their ExternalSecret, workers 40 to 49 share a few.
func updateRandomly(w int) {
	versions := []string{"", "1.0", "2.0"}
	statuses := []v1.ConditionStatus{v1.ConditionTrue, v1.ConditionFalse}
	r := rand.New(rand.NewSource(int64(w)))
	for range 1500 {
		name := fmt.Sprintf("es-%d", w)
		if w >= 40 {
			name = fmt.Sprintf("shared-%d", r.Intn(3))
		}
		es := &esv1.ExternalSecret{Name: name, Namespace: "ns",
			Labels: map[string]string{"app.kubernetes.io/version": versions[r.Intn(len(versions))]}}
		ct := esv1.ExternalSecretReady
		if r.Intn(10) == 0 {
			ct = esv1.ExternalSecretDeleted
		}
		cond := &esv1.ExternalSecretStatusCondition{Type: ct, Status: statuses[r.Intn(len(statuses))]}
		UpdateExternalSecretCondition(es, cond, float64(r.Intn(2)))
	}
}

// assertIndexMatchesGauge requires every gauge series to be in the index and
// the other way round.
func assertIndexMatchesGauge(t *testing.T, g *prometheus.GaugeVec) {
	t.Helper()
	inGauge := map[string]bool{}
	for line := range strings.SplitSeq(snapshot(t, g), "\n") {
		if line != "" {
			inGauge[line[:strings.LastIndex(line, " ")]] = true
		}
	}
	inIndex := 0
	for _, byCond := range condIndex.entries {
		for _, sets := range byCond {
			for _, lvs := range sets {
				inIndex++
				if key := seriesKey(lvs); !inGauge[key] {
					t.Fatalf("index has a series that is not in the gauge: %s", key)
				}
			}
		}
	}
	if inIndex != len(inGauge) {
		t.Fatalf("gauge has %d series, index has %d", len(inGauge), inIndex)
	}
}

// seriesKey renders label values in the same form as snapshot: sorted name=value pairs.
func seriesKey(lvs []string) string {
	names := ctrlmetrics.ConditionMetricLabelNames
	parts := make([]string, 0, len(names))
	for i, n := range names {
		parts = append(parts, n+"="+lvs[i])
	}
	slices.Sort(parts)
	return strings.Join(parts, ",")
}

// newTestGauge sets the label tables, starts an empty index and points the
// package at a private, unregistered gauge, which SetUpMetrics cannot do twice.
func newTestGauge(name string, extended bool) *prometheus.GaugeVec {
	setUpLabels(extended)
	condIndex = newConditionIndex()
	g := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: name}, ctrlmetrics.ConditionMetricLabelNames)
	gaugeVecMetrics = map[string]*prometheus.GaugeVec{ExternalSecretStatusConditionKey: g}
	return g
}

// setUpLabels resets the label tables, which SetUpLabelNames only extends, so
// tests can switch the extended labels setting in any order.
func setUpLabels(extended bool) {
	clear(ctrlmetrics.ConditionMetricLabels)
	clear(ctrlmetrics.NonConditionMetricLabels)
	ctrlmetrics.SetUpLabelNames(extended)
}
