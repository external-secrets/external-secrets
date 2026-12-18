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
	"maps"
	"math/rand"
	"sort"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	v1 "k8s.io/api/core/v1"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	ctrlmetrics "github.com/external-secrets/external-secrets/pkg/controllers/metrics"
)

func snapshot(t *testing.T, g *prometheus.GaugeVec) string {
	t.Helper()
	reg := prometheus.NewPedanticRegistry()
	reg.MustRegister(g)
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, mf := range mfs {
		for _, m := range mf.GetMetric() {
			var parts []string
			for _, l := range m.GetLabel() {
				parts = append(parts, l.GetName()+"="+l.GetValue())
			}
			sort.Strings(parts)
			lines = append(lines, fmt.Sprintf("%s %v", strings.Join(parts, ","), m.GetGauge().GetValue()))
		}
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// TestConditionSeriesMatchReference requires the same series as the previous
// DeletePartialMatch implementation after every random update, with extended
// labels off and on.
func TestConditionSeriesMatchReference(t *testing.T) {
	for _, extended := range []bool{false, true} {
		t.Run(fmt.Sprintf("extendedLabels=%v", extended), func(t *testing.T) {
			newG := newTestGauge("new", extended)
			refG := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "ref"}, ctrlmetrics.ConditionMetricLabelNames)

			r := rand.New(rand.NewSource(42))
			versions := []string{"", "1.0", "2.0", "3.0"}
			conds := []esv1.ExternalSecretConditionType{esv1.ExternalSecretReady, esv1.ExternalSecretDeleted}
			statuses := []v1.ConditionStatus{v1.ConditionTrue, v1.ConditionFalse, v1.ConditionUnknown}
			for step := range 4000 {
				es := &esv1.ExternalSecret{
					Name: fmt.Sprintf("es-%d", r.Intn(4)), Namespace: fmt.Sprintf("ns-%d", r.Intn(2)),
					Labels: map[string]string{"app.kubernetes.io/version": versions[r.Intn(len(versions))]}}
				if r.Intn(3) == 0 {
					maps.DeleteFunc(es.Labels, func(string, string) bool { return true })
				}
				cond := &esv1.ExternalSecretStatusCondition{Type: conds[r.Intn(len(conds))], Status: statuses[r.Intn(len(statuses))]}
				val := float64(r.Intn(2))
				UpdateExternalSecretCondition(es, cond, val)
				referenceUpdate(refG, es, cond, val)
				if a, b := snapshot(t, newG), snapshot(t, refG); a != b {
					t.Fatalf("step %d: series differ\n--- indexed ---\n%s\n--- reference ---\n%s", step, a, b)
				}
			}
		})
	}
}

// referenceUpdate is the previous DeletePartialMatch implementation.
func referenceUpdate(externalSecretCondition *prometheus.GaugeVec, es *esv1.ExternalSecret, condition *esv1.ExternalSecretStatusCondition, value float64) {
	esInfo := make(map[string]string)
	esInfo["name"] = es.Name
	esInfo["namespace"] = es.Namespace
	maps.Copy(esInfo, es.Labels)
	conditionLabels := ctrlmetrics.RefineConditionMetricLabels(esInfo)

	baseLabels := prometheus.Labels{
		"name":      es.Name,
		"namespace": es.Namespace,
	}

	switch condition.Type {
	case esv1.ExternalSecretDeleted:
		baseLabels["condition"] = string(esv1.ExternalSecretReady)
		baseLabels["status"] = string(v1.ConditionFalse)
		externalSecretCondition.DeletePartialMatch(baseLabels)

		baseLabels["status"] = string(v1.ConditionTrue)
		externalSecretCondition.DeletePartialMatch(baseLabels)
		delete(baseLabels, "condition")
		delete(baseLabels, "status")

	case esv1.ExternalSecretReady:
		baseLabels["condition"] = string(esv1.ExternalSecretDeleted)
		baseLabels["status"] = string(v1.ConditionFalse)
		externalSecretCondition.DeletePartialMatch(baseLabels)

		baseLabels["status"] = string(v1.ConditionTrue)
		externalSecretCondition.DeletePartialMatch(baseLabels)
		delete(baseLabels, "condition")
		delete(baseLabels, "status")

		switch condition.Status {
		case v1.ConditionFalse:
			baseLabels["condition"] = string(esv1.ExternalSecretReady)
			baseLabels["status"] = string(v1.ConditionTrue)
			externalSecretCondition.DeletePartialMatch(baseLabels)
			delete(baseLabels, "condition")
			delete(baseLabels, "status")

			externalSecretCondition.With(ctrlmetrics.RefineLabels(conditionLabels,
				map[string]string{
					"condition": string(esv1.ExternalSecretReady),
					"status":    string(v1.ConditionTrue),
				})).Set(0)
		case v1.ConditionTrue:
			baseLabels["condition"] = string(esv1.ExternalSecretReady)
			baseLabels["status"] = string(v1.ConditionFalse)
			externalSecretCondition.DeletePartialMatch(baseLabels)
			delete(baseLabels, "condition")
			delete(baseLabels, "status")

			externalSecretCondition.With(ctrlmetrics.RefineLabels(conditionLabels,
				map[string]string{
					"condition": string(esv1.ExternalSecretReady),
					"status":    string(v1.ConditionFalse),
				})).Set(0)
		case v1.ConditionUnknown:
			break
		default:
			break
		}

	default:
		break
	}

	externalSecretCondition.With(ctrlmetrics.RefineLabels(conditionLabels,
		map[string]string{
			"condition": string(condition.Type),
			"status":    string(condition.Status),
		})).Set(value)
}

// newTestGauge sets the label tables and points the package at a private,
// unregistered gauge, which SetUpMetrics cannot do twice.
func newTestGauge(name string, extended bool) *prometheus.GaugeVec {
	setUpLabels(extended)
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
