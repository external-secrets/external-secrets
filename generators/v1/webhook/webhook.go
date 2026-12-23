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

// Package webhook provides functionality for generating secrets through webhook calls.
package webhook

import (
	"context"
	"encoding/json"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	genv1alpha1 "github.com/external-secrets/external-secrets/apis/generators/v1alpha1"
	esmeta "github.com/external-secrets/external-secrets/apis/meta/v1"
	"github.com/external-secrets/external-secrets/providers/v1/webhook/pkg/webhook"
	"github.com/external-secrets/external-secrets/runtime/esutils"
)

type serviceAccountTokenFetcher func(context.Context, esmeta.ServiceAccountSelector, string) (string, error)

const (
	webhookLabelKey   = "external-secrets.io/type"
	webhookLabelValue = "webhook"
)

// Webhook represents a generator that calls external webhooks to generate secrets.
// A single instance serves every Generate call, so it must not hold per-call state;
// the func fields below are construction-time hooks, never written during a call.
type Webhook struct {
	fetchServiceAccountToken             serviceAccountTokenFetcher
	serviceAccountTokenFetchingIsEnabled func() bool
}

// Generate creates secrets by making webhook calls to external services.
func (w *Webhook) Generate(ctx context.Context, jsonSpec *apiextensions.JSON, kclient client.Client, ns string) (map[string][]byte, genv1alpha1.GeneratorProviderState, error) {
	resource, provider, err := parseSpec(jsonSpec.Raw)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to parse provider spec: %w", err)
	}
	wh := webhook.Webhook{
		Kube:          kclient,
		Namespace:     ns,
		EnforceLabels: true,
		ClusterScoped: false,
	}
	wh.HTTP, err = wh.GetHTTPClient(ctx, provider)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to prepare provider http client: %w", err)
	}
	if resource.Spec.ServiceAccountRef != nil {
		isEnabled := w.serviceAccountTokenFetchingIsEnabled
		if isEnabled == nil {
			isEnabled = webhook.IsServiceAccountTokenFetchingEnabled
		}
		if !isEnabled() {
			return nil, nil, fmt.Errorf("serviceAccountRef requires --unsafe-allow-webhook-service-account-token-fetching")
		}
		ref := *resource.Spec.ServiceAccountRef
		if ref.Namespace != nil && *ref.Namespace != ns {
			return nil, nil, fmt.Errorf("serviceAccountRef.namespace %q must match the namespace %q of the referencing object", *ref.Namespace, ns)
		}
		serviceAccount := &corev1.ServiceAccount{}
		if err := kclient.Get(ctx, client.ObjectKey{Name: ref.Name, Namespace: ns}, serviceAccount); err != nil {
			return nil, nil, fmt.Errorf("failed to get service account %q: %w", client.ObjectKey{Name: ref.Name, Namespace: ns}, err)
		}
		if serviceAccount.Labels[webhookLabelKey] != webhookLabelValue {
			return nil, nil, fmt.Errorf("service account %q must have label %q", client.ObjectKey{Name: ref.Name, Namespace: ns}, webhookLabelKey+"="+webhookLabelValue)
		}
		fetchToken := w.fetchServiceAccountToken
		if fetchToken == nil {
			fetchToken = esutils.FetchServiceAccountToken
		}
		token, err := fetchToken(ctx, ref, ns)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to fetch service account token: %w", err)
		}
		wh.RuntimeTemplateData = map[string]map[string]string{
			"serviceAccount": {
				"token": token,
			},
		}
	}
	data, err := wh.GetSecretMap(ctx, provider, nil)
	return data, nil, err
}

// Cleanup performs any necessary cleanup operations after secret generation.
func (w *Webhook) Cleanup(_ context.Context, _ *apiextensions.JSON, _ genv1alpha1.GeneratorProviderState, _ client.Client, _ string) error {
	return nil
}

func parseSpec(data []byte) (*genv1alpha1.Webhook, *webhook.Spec, error) {
	var spec genv1alpha1.Webhook
	err := json.Unmarshal(data, &spec)
	if err != nil {
		return nil, nil, err
	}
	out := webhook.Spec{}
	d, err := json.Marshal(spec.Spec)
	if err != nil {
		return nil, nil, err
	}
	err = json.Unmarshal(d, &out)
	return &spec, &out, err
}

// NewGenerator creates a new Generator instance.
func NewGenerator() genv1alpha1.Generator {
	return &Webhook{}
}

// Kind returns the generator kind.
func Kind() string {
	return string(genv1alpha1.GeneratorKindWebhook)
}
