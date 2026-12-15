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

package cesmetrics

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/external-secrets/external-secrets/pkg/controllers/metrics"
)

func TestUpdateClusterExternalSecretCondition(t *testing.T) {
	// Evacuate the original condition metric labels
	tmpConditionMetricLabels := metrics.ConditionMetricLabels
	defer func() {
		metrics.ConditionMetricLabels = tmpConditionMetricLabels
	}()
	metrics.ConditionMetricLabels = map[string]string{"name": "", "namespace": "", "condition": "", "status": ""}

	name := "test"

	tests := []struct {
		desc           string
		condition      *esv1.ClusterExternalSecretStatusCondition
		expectedCount  int
		expectedValues []struct {
			labels        prometheus.Labels
			expectedValue float64
		}
	}{
		{
			desc: "ConditionTrue",
			condition: &esv1.ClusterExternalSecretStatusCondition{
				Type:   esv1.ClusterExternalSecretReady,
				Status: v1.ConditionTrue,
			},
			expectedValues: []struct {
				labels        prometheus.Labels
				expectedValue float64
			}{
				{
					labels: prometheus.Labels{
						"namespace": "",
						"name":      name,
						"condition": "Ready",
						"status":    "True",
					},
					expectedValue: 1.0,
				},
				{
					labels: prometheus.Labels{
						"namespace": "",
						"name":      name,
						"condition": "Ready",
						"status":    "False",
					},
					expectedValue: 0.0,
				},
			},
		},
		{
			desc: "ConditionFalse",
			condition: &esv1.ClusterExternalSecretStatusCondition{
				Type:   esv1.ClusterExternalSecretReady,
				Status: v1.ConditionFalse,
			},
			expectedValues: []struct {
				labels        prometheus.Labels
				expectedValue float64
			}{
				{
					labels: prometheus.Labels{
						"namespace": "",
						"name":      name,
						"condition": "Ready",
						"status":    "True",
					},
					expectedValue: 0.0,
				},
				{
					labels: prometheus.Labels{
						"namespace": "",
						"name":      name,
						"condition": "Ready",
						"status":    "False",
					},
					expectedValue: 1.0,
				},
			},
		},
		{
			desc: "ConditionUnknown",
			condition: &esv1.ClusterExternalSecretStatusCondition{
				Type:   esv1.ClusterExternalSecretReady,
				Status: v1.ConditionUnknown,
			},
			expectedValues: []struct {
				labels        prometheus.Labels
				expectedValue float64
			}{
				{
					labels: prometheus.Labels{
						"namespace": "",
						"name":      name,
						"condition": "Ready",
						"status":    "Unknown",
					},
					expectedValue: 1.0,
				},
				{
					labels: prometheus.Labels{
						"namespace": "",
						"name":      name,
						"condition": "Ready",
						"status":    "True",
					},
					expectedValue: 0.0,
				},
				{
					labels: prometheus.Labels{
						"namespace": "",
						"name":      name,
						"condition": "Ready",
						"status":    "False",
					},
					expectedValue: 0.0,
				},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.desc, func(t *testing.T) {
			ces := &esv1.ClusterExternalSecret{
				Name: name,
			}

			// Evacuate the original gauge vec
			tmpGaugeVec := GetGaugeVec(ClusterExternalSecretStatusConditionKey)
			defer func() {
				gaugeVecMetrics[ClusterExternalSecretStatusConditionKey] = tmpGaugeVec
			}()

			gaugeVec := prometheus.NewGaugeVec(prometheus.GaugeOpts{
				Subsystem: "csmetrics",
				Name:      "TestUpdateClusterExternalSecretCondition",
			}, []string{"name", "namespace", "condition", "status"})

			gaugeVecMetrics[ClusterExternalSecretStatusConditionKey] = gaugeVec
			UpdateClusterExternalSecretCondition(ces, test.condition)

			if got := testutil.CollectAndCount(gaugeVec); got != len(test.expectedValues) {
				t.Fatalf("unexpected number of calls: got: %d, expected: %d", got, len(test.expectedValues))
			}

			for i, expected := range test.expectedValues {
				if got := testutil.ToFloat64(gaugeVec.With(expected.labels)); got != expected.expectedValue {
					t.Fatalf("#%d received unexpected gauge value: got: %v, expected: %v", i, got, expected.expectedValue)
				}
			}
		})
	}
}

func TestUpdateClusterExternalSecretConditionTransitions(t *testing.T) {
	tmpConditionMetricLabels := metrics.ConditionMetricLabels
	defer func() {
		metrics.ConditionMetricLabels = tmpConditionMetricLabels
	}()
	metrics.ConditionMetricLabels = map[string]string{"name": "", "namespace": "", "condition": "", "status": "", "team": ""}

	ces := &esv1.ClusterExternalSecret{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "ces-metrics-repro",
			Labels: map[string]string{"team": "platform"},
		},
	}

	tmpGaugeVec := GetGaugeVec(ClusterExternalSecretStatusConditionKey)
	defer func() {
		gaugeVecMetrics[ClusterExternalSecretStatusConditionKey] = tmpGaugeVec
	}()

	gaugeVec := prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Subsystem: "csmetrics",
		Name:      "TestUpdateClusterExternalSecretConditionTransitions",
	}, []string{"name", "namespace", "condition", "status", "team"})
	gaugeVecMetrics[ClusterExternalSecretStatusConditionKey] = gaugeVec

	ready := esv1.ClusterExternalSecretReady
	UpdateClusterExternalSecretCondition(ces, &esv1.ClusterExternalSecretStatusCondition{Type: ready, Status: v1.ConditionTrue})

	// A namespace fails to provision: Ready flips to False and the gauge must follow it.
	UpdateClusterExternalSecretCondition(ces, &esv1.ClusterExternalSecretStatusCondition{Type: ready, Status: v1.ConditionFalse})

	expected := `
# HELP csmetrics_TestUpdateClusterExternalSecretConditionTransitions
# TYPE csmetrics_TestUpdateClusterExternalSecretConditionTransitions gauge
csmetrics_TestUpdateClusterExternalSecretConditionTransitions{condition="Ready",name="ces-metrics-repro",namespace="",status="False",team="platform"} 1
csmetrics_TestUpdateClusterExternalSecretConditionTransitions{condition="Ready",name="ces-metrics-repro",namespace="",status="True",team="platform"} 0
`
	if err := testutil.CollectAndCompare(gaugeVec, strings.NewReader(expected)); err != nil {
		t.Fatalf("unexpected metrics after failure: %v", err)
	}

	// The conflict is resolved: Ready recovers to True and the stale False series is replaced.
	UpdateClusterExternalSecretCondition(ces, &esv1.ClusterExternalSecretStatusCondition{Type: ready, Status: v1.ConditionTrue})

	expected = `
# HELP csmetrics_TestUpdateClusterExternalSecretConditionTransitions
# TYPE csmetrics_TestUpdateClusterExternalSecretConditionTransitions gauge
csmetrics_TestUpdateClusterExternalSecretConditionTransitions{condition="Ready",name="ces-metrics-repro",namespace="",status="False",team="platform"} 0
csmetrics_TestUpdateClusterExternalSecretConditionTransitions{condition="Ready",name="ces-metrics-repro",namespace="",status="True",team="platform"} 1
`
	if err := testutil.CollectAndCompare(gaugeVec, strings.NewReader(expected)); err != nil {
		t.Fatalf("unexpected metrics after recovery: %v", err)
	}
}
