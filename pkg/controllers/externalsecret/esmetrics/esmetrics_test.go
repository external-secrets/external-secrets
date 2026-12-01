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
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	ctrlmetrics "github.com/external-secrets/external-secrets/pkg/controllers/metrics"
)

func TestDeleteExternalSecretMetrics(t *testing.T) {
	ctrlmetrics.SetUpLabelNames(false)
	SetUpMetrics()

	const (
		name      = "es"
		namespace = "ns"
	)
	labels := prometheus.Labels{"name": name, "namespace": namespace}
	conditionLabels := prometheus.Labels{
		"name":      name,
		"namespace": namespace,
		"condition": "Ready",
		"status":    "True",
	}

	GetCounterVec(SyncCallsKey).With(labels).Inc()
	GetCounterVec(SyncCallsErrorKey).With(labels).Inc()
	GetGaugeVec(ExternalSecretReconcileDurationKey).With(labels).Set(1)
	GetGaugeVec(ExternalSecretStatusConditionKey).With(conditionLabels).Set(1)

	// A series of another object must survive the deletion.
	otherLabels := prometheus.Labels{"name": "other", "namespace": namespace}
	GetCounterVec(SyncCallsKey).With(otherLabels).Inc()

	DeleteExternalSecretMetrics(name, namespace)

	if got := testutil.CollectAndCount(GetCounterVec(SyncCallsKey)); got != 1 {
		t.Errorf("expected only the other object's sync_calls_total series to survive, got %d", got)
	}
	if got := testutil.ToFloat64(GetCounterVec(SyncCallsKey).With(otherLabels)); got != 1 {
		t.Errorf("expected the other object's sync_calls_total to be kept at 1, got %v", got)
	}
	for _, key := range []string{SyncCallsErrorKey} {
		if got := testutil.CollectAndCount(GetCounterVec(key)); got != 0 {
			t.Errorf("%s still has %d series for the deleted object", key, got)
		}
	}
	for _, key := range []string{ExternalSecretReconcileDurationKey, ExternalSecretStatusConditionKey} {
		if got := testutil.CollectAndCount(GetGaugeVec(key)); got != 0 {
			t.Errorf("%s still has %d series for the deleted object", key, got)
		}
	}
}
