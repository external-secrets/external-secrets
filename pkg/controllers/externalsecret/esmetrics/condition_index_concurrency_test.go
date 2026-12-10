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
			setUpLabels(extended)
			condIndex = &conditionIndex{entries: map[esKey]map[conditionKey][][]string{}}
			g := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "conc"}, ctrlmetrics.ConditionMetricLabelNames)
			gaugeVecMetrics = map[string]*prometheus.GaugeVec{ExternalSecretStatusConditionKey: g}

			versions := []string{"", "1.0", "2.0"}
			var wg sync.WaitGroup
			for w := range 50 {
				wg.Add(1)
				go func(w int) {
					defer wg.Done()
					r := rand.New(rand.NewSource(int64(w)))
					for range 1500 {
						name := fmt.Sprintf("es-%d", w) // own ExternalSecret
						if w >= 40 {
							name = fmt.Sprintf("shared-%d", r.Intn(3)) // a few shared by several goroutines
						}
						es := &esv1.ExternalSecret{Name: name, Namespace: "ns",
							Labels: map[string]string{"app.kubernetes.io/version": versions[r.Intn(3)]}}
						ct := esv1.ExternalSecretReady
						if r.Intn(10) == 0 {
							ct = esv1.ExternalSecretDeleted
						}
						st := []v1.ConditionStatus{v1.ConditionTrue, v1.ConditionFalse}[r.Intn(2)]
						UpdateExternalSecretCondition(es, &esv1.ExternalSecretStatusCondition{Type: ct, Status: st}, float64(r.Intn(2)))
					}
				}(w)
			}
			wg.Wait()

			// every gauge series must be in the index and the other way round
			inGauge := map[string]bool{}
			for line := range strings.SplitSeq(snapshot(t, g), "\n") {
				if line == "" {
					continue
				}
				inGauge[line[:strings.LastIndex(line, " ")]] = true
			}
			inIndex := 0
			for ek, byCond := range condIndex.entries {
				for ck, sets := range byCond {
					for _, lvs := range sets {
						inIndex++
						names := ctrlmetrics.ConditionMetricLabelNames
						parts := make([]string, 0, len(names))
						for i, n := range names {
							parts = append(parts, n+"="+lvs[i])
						}
						_ = ek
						_ = ck
						sortStrings(parts)
						if !inGauge[strings.Join(parts, ",")] {
							t.Fatalf("index has a series that is not in the gauge: %v", parts)
						}
					}
				}
			}
			if inIndex != len(inGauge) {
				t.Fatalf("gauge has %d series, index has %d", len(inGauge), inIndex)
			}
		})
	}
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// setUpLabels resets the label tables, which SetUpLabelNames only extends, so
// tests can switch the extended labels setting in any order.
func setUpLabels(extended bool) {
	clear(ctrlmetrics.ConditionMetricLabels)
	clear(ctrlmetrics.NonConditionMetricLabels)
	ctrlmetrics.SetUpLabelNames(extended)
}
