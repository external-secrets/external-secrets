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
package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
	corev1 "k8s.io/api/core/v1"
	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	genv1alpha1 "github.com/external-secrets/external-secrets/apis/generators/v1alpha1"
	esmeta "github.com/external-secrets/external-secrets/apis/meta/v1"
)

type testCase struct {
	Case string `json:"case,omitempty"`
	Args args   `json:"args"`
	Want want   `json:"want"`
}

type args struct {
	URL        string `json:"url,omitempty"`
	Body       string `json:"body,omitempty"`
	Timeout    string `json:"timeout,omitempty"`
	Key        string `json:"key,omitempty"`
	Property   string `json:"property,omitempty"`
	Version    string `json:"version,omitempty"`
	JSONPath   string `json:"jsonpath,omitempty"`
	Response   string `json:"response,omitempty"`
	StatusCode int    `json:"statuscode,omitempty"`
}

type want struct {
	Path      string            `json:"path,omitempty"`
	Err       string            `json:"err,omitempty"`
	Result    string            `json:"result,omitempty"`
	ResultMap map[string]string `json:"resultmap,omitempty"`
}

var testCases = `
case: error url
args:
  url: /api/getsecret?id={{ .unclosed.template
want:
  err: failed to parse url
---
case: error body
args:
  url: /api/getsecret?id={{ .remoteRef.key }}&version={{ .remoteRef.version }}
  body: Body error {{ .unclosed.template
want:
  err: failed to parse body
---
case: error connection
args:
  url: 1/api/getsecret?id={{ .remoteRef.key }}&version={{ .remoteRef.version }}
want:
  err: failed to call endpoint
---
case: error no secret err
args:
  url: /api/getsecret?id=testkey&version=1
  key: testkey
  version: 1
  statuscode: 404
  response: not found
want:
  path: /api/getsecret?id=testkey&version=1
  err: ` + esv1.NoSecretErr.Error() + `
---
case: error server error
args:
  url: /api/getsecret?id=testkey&version=1
  key: testkey
  version: 1
  statuscode: 500
  response: server error
want:
  path: /api/getsecret?id=testkey&version=1
  err: endpoint gave error 500
---
case: error bad json
args:
  url: /api/getsecret?id=testkey&version=1
  key: testkey
  version: 1
  jsonpath: $.result.thesecret
  response: '{"result":{"thesecret":"secret-value"}'
want:
  path: /api/getsecret?id=testkey&version=1
  err: failed to parse response json
---
case: error bad jsonpath
args:
  url: /api/getsecret?id=testkey&version=1
  key: testkey
  version: 1
  jsonpath: $.result.thesecret
  response: '{"result":{"nosecret":"secret-value"}}'
want:
  path: /api/getsecret?id=testkey&version=1
  err: failed to get response path
---
case: pull data out of map
args:
  url: /api/getsecret?id=testkey&version=1
  key: testkey
  version: 1
  jsonpath: $.result.thesecret
  response: '{"result":{"thesecret":{"one":"secret-value"}}}'
want:
  path: /api/getsecret?id=testkey&version=1
  err: ''
  result: '{"one":"secret-value"}'
---
case: not valid response path
args:
  url: /api/getsecret?id=testkey&version=1
  key: testkey
  version: 1
  jsonpath: $.result.unexisting
  response: '{"result":{"thesecret":{"one":"secret-value"}}}'
want:
  path: /api/getsecret?id=testkey&version=1
  err: 'failed to get response path'
  result: ''
---
case: response path not json
args:
  url: /api/getsecret?id=testkey&version=1
  key: testkey
  version: 1
  jsonpath: $.result.thesecret
  response: '{"result":{"thesecret":[{"one":"secret-value"}]}}'
want:
  path: /api/getsecret?id=testkey&version=1
  err: 'failed to get response (wrong type:'
  result: ''
`

func TestWebhookGetSecret(t *testing.T) {
	ydec := yaml.NewDecoder(bytes.NewReader([]byte(testCases)))
	for {
		var tc testCase
		if err := ydec.Decode(&tc); err != nil {
			if !errors.Is(err, io.EOF) {
				t.Errorf("testcase decode error %v", err)
			}
			break
		}
		runTestCase(tc, t)
	}
}

func TestWebhookServiceAccountToken(t *testing.T) {
	const token = "header.payload.signature"
	namespace := "target-namespace"
	var requestBody string
	ts := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			t.Fatal(err)
		}
		requestBody = string(body)
		rw.Header().Set("Content-Type", "application/json")
		_, _ = rw.Write([]byte(`{"bearerToken":"generated-token"}`))
	}))
	defer ts.Close()

	resource := &genv1alpha1.Webhook{
		Spec: genv1alpha1.WebhookSpec{
			ServiceAccountRef: &esmeta.ServiceAccountSelector{
				Name:      "workload",
				Namespace: &namespace,
				Audiences: []string{"api.example.com"},
			},
			Method: http.MethodPost,
			URL:    ts.URL,
			Body:   `{"oidcToken":"{{ .serviceAccount.token }}"}`,
			Result: genv1alpha1.WebhookResult{},
		},
	}
	raw, err := json.Marshal(resource)
	if err != nil {
		t.Fatal(err)
	}

	var gotRef esmeta.ServiceAccountSelector
	var gotNamespace string
	generator := &Webhook{
		serviceAccountTokenFetchingIsEnabled: func() bool { return true },
		fetchServiceAccountToken: func(_ context.Context, ref esmeta.ServiceAccountSelector, namespace string) (string, error) {
			gotRef = ref
			gotNamespace = namespace
			return token, nil
		},
	}
	kube := clientfake.NewClientBuilder().WithObjects(webhookServiceAccount("workload", namespace, webhookLabelValue)).Build()
	result, _, err := generator.Generate(context.Background(), &apiextensions.JSON{Raw: raw}, kube, namespace)
	if err != nil {
		t.Fatal(err)
	}
	if gotRef.Name != "workload" {
		t.Fatalf("service account name = %q, want workload", gotRef.Name)
	}
	if !slices.Equal(gotRef.Audiences, []string{"api.example.com"}) {
		t.Fatalf("service account audiences = %v, want [api.example.com]", gotRef.Audiences)
	}
	if gotNamespace != namespace {
		t.Fatalf("namespace = %q, want %s", gotNamespace, namespace)
	}
	if requestBody != `{"oidcToken":"header.payload.signature"}` {
		t.Fatalf("request body = %q", requestBody)
	}
	if string(result["bearerToken"]) != "generated-token" {
		t.Fatalf("bearer token = %q, want generated-token", result["bearerToken"])
	}
}

func TestWebhookServiceAccountTokenNamespaceMismatch(t *testing.T) {
	namespace := "other-namespace"
	resource := &genv1alpha1.Webhook{
		Spec: genv1alpha1.WebhookSpec{
			ServiceAccountRef: &esmeta.ServiceAccountSelector{
				Name:      "workload",
				Namespace: &namespace,
			},
			URL:    "https://example.com",
			Result: genv1alpha1.WebhookResult{},
		},
	}
	raw, err := json.Marshal(resource)
	if err != nil {
		t.Fatal(err)
	}

	fetchCalled := false
	generator := &Webhook{
		serviceAccountTokenFetchingIsEnabled: func() bool { return true },
		fetchServiceAccountToken: func(context.Context, esmeta.ServiceAccountSelector, string) (string, error) {
			fetchCalled = true
			return "header.payload.signature", nil
		},
	}
	_, _, err = generator.Generate(context.Background(), &apiextensions.JSON{Raw: raw}, nil, "target-namespace")
	if err == nil || !strings.Contains(err.Error(), `serviceAccountRef.namespace "other-namespace" must match the namespace "target-namespace"`) {
		t.Fatalf("unexpected error: %v", err)
	}
	if fetchCalled {
		t.Fatal("service account token was fetched for a mismatched namespace")
	}
}

func TestWebhookServiceAccountTokenError(t *testing.T) {
	const namespace = "target-namespace"
	resource := &genv1alpha1.Webhook{
		Spec: genv1alpha1.WebhookSpec{
			ServiceAccountRef: &esmeta.ServiceAccountSelector{Name: "workload"},
			URL:               "https://example.com",
			Result:            genv1alpha1.WebhookResult{},
		},
	}
	raw, err := json.Marshal(resource)
	if err != nil {
		t.Fatal(err)
	}

	generator := &Webhook{
		serviceAccountTokenFetchingIsEnabled: func() bool { return true },
		fetchServiceAccountToken: func(context.Context, esmeta.ServiceAccountSelector, string) (string, error) {
			return "", errors.New("token request failed")
		},
	}
	kube := clientfake.NewClientBuilder().WithObjects(webhookServiceAccount("workload", namespace, webhookLabelValue)).Build()
	_, _, err = generator.Generate(context.Background(), &apiextensions.JSON{Raw: raw}, kube, namespace)
	if err == nil || !strings.Contains(err.Error(), "failed to fetch service account token: token request failed") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestWebhookServiceAccountTokenLabel(t *testing.T) {
	tests := []struct {
		name  string
		label string
	}{
		{name: "missing"},
		{name: "incorrect", label: "other"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			const namespace = "target-namespace"
			resource := &genv1alpha1.Webhook{
				Spec: genv1alpha1.WebhookSpec{
					ServiceAccountRef: &esmeta.ServiceAccountSelector{Name: "workload"},
					URL:               "https://example.com",
					Result:            genv1alpha1.WebhookResult{},
				},
			}
			raw, err := json.Marshal(resource)
			if err != nil {
				t.Fatal(err)
			}

			fetchCalled := false
			generator := &Webhook{
				serviceAccountTokenFetchingIsEnabled: func() bool { return true },
				fetchServiceAccountToken: func(context.Context, esmeta.ServiceAccountSelector, string) (string, error) {
					fetchCalled = true
					return "header.payload.signature", nil
				},
			}
			kube := clientfake.NewClientBuilder().WithObjects(webhookServiceAccount("workload", namespace, tt.label)).Build()
			_, _, err = generator.Generate(context.Background(), &apiextensions.JSON{Raw: raw}, kube, namespace)
			if err == nil || !strings.Contains(err.Error(), `must have label "external-secrets.io/type=webhook"`) {
				t.Fatalf("unexpected error: %v", err)
			}
			if fetchCalled {
				t.Fatal("service account token was fetched without the required label")
			}
		})
	}
}

func TestWebhookServiceAccountTokenFeatureDisabled(t *testing.T) {
	resource := &genv1alpha1.Webhook{
		Spec: genv1alpha1.WebhookSpec{
			ServiceAccountRef: &esmeta.ServiceAccountSelector{Name: "workload"},
			URL:               "https://example.com",
			Result:            genv1alpha1.WebhookResult{},
		},
	}
	raw, err := json.Marshal(resource)
	if err != nil {
		t.Fatal(err)
	}

	fetchCalled := false
	generator := &Webhook{
		serviceAccountTokenFetchingIsEnabled: func() bool { return false },
		fetchServiceAccountToken: func(context.Context, esmeta.ServiceAccountSelector, string) (string, error) {
			fetchCalled = true
			return "header.payload.signature", nil
		},
	}
	_, _, err = generator.Generate(context.Background(), &apiextensions.JSON{Raw: raw}, nil, "target-namespace")
	if err == nil || !strings.Contains(err.Error(), "serviceAccountRef requires --unsafe-allow-webhook-service-account-token-fetching") {
		t.Fatalf("unexpected error: %v", err)
	}
	if fetchCalled {
		t.Fatal("service account token was fetched while the feature was disabled")
	}
}

func TestWebhookGenerateConcurrentCalls(t *testing.T) {
	const calls = 16
	const namespace = "target-namespace"
	ts := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			rw.WriteHeader(http.StatusInternalServerError)
			return
		}
		rw.Header().Set("Content-Type", "application/json")
		_, _ = rw.Write(body)
	}))
	defer ts.Close()

	generator := &Webhook{
		serviceAccountTokenFetchingIsEnabled: func() bool { return true },
		fetchServiceAccountToken: func(_ context.Context, ref esmeta.ServiceAccountSelector, _ string) (string, error) {
			return "token-for-" + ref.Name, nil
		},
	}
	serviceAccounts := make([]client.Object, calls)
	for i := range calls {
		serviceAccounts[i] = webhookServiceAccount(fmt.Sprintf("workload-%d", i), namespace, webhookLabelValue)
	}
	kube := clientfake.NewClientBuilder().WithObjects(serviceAccounts...).Build()

	var wg sync.WaitGroup
	for i := range calls {
		wg.Go(func() {
			name := fmt.Sprintf("workload-%d", i)
			resource := &genv1alpha1.Webhook{
				Spec: genv1alpha1.WebhookSpec{
					ServiceAccountRef: &esmeta.ServiceAccountSelector{Name: name},
					URL:               ts.URL,
					Body:              `{"oidcToken":"{{ .serviceAccount.token }}"}`,
					Result:            genv1alpha1.WebhookResult{},
				},
			}
			raw, err := json.Marshal(resource)
			if err != nil {
				t.Errorf("marshal spec: %v", err)
				return
			}
			result, _, err := generator.Generate(context.Background(), &apiextensions.JSON{Raw: raw}, kube, namespace)
			if err != nil {
				t.Errorf("generate %s: %v", name, err)
				return
			}
			want := "token-for-" + name
			if got := string(result["oidcToken"]); got != want {
				t.Errorf("call %s used token from another call: got %s", name, got)
			}
		})
	}
	wg.Wait()
}

func webhookServiceAccount(name, namespace, labelValue string) *corev1.ServiceAccount {
	labels := map[string]string{}
	if labelValue != "" {
		labels[webhookLabelKey] = labelValue
	}
	return &corev1.ServiceAccount{
		Name:      name,
		Namespace: namespace,
		Labels:    labels,
	}
}

func testCaseServer(tc testCase, t *testing.T) *httptest.Server {
	// Start a new server for every test case because the server wants to check the expected api path
	return httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		if tc.Want.Path != "" && req.URL.String() != tc.Want.Path {
			t.Errorf("%s: unexpected api path: %s, expected %s", tc.Case, req.URL.String(), tc.Want.Path)
		}
		if tc.Args.StatusCode != 0 {
			rw.WriteHeader(tc.Args.StatusCode)
		}
		rw.Write([]byte(tc.Args.Response))
	}))
}

func parseTimeout(timeout string) (*metav1.Duration, error) {
	if timeout == "" {
		return nil, nil
	}
	dur, err := time.ParseDuration(timeout)
	if err != nil {
		return nil, err
	}
	return &metav1.Duration{Duration: dur}, nil
}

func runTestCase(tc testCase, t *testing.T) {
	ts := testCaseServer(tc, t)
	defer ts.Close()

	testStore := makeGenerator(ts.URL, tc.Args)
	jsonRes, err := json.Marshal(testStore)
	if err != nil {
		t.Errorf("%s: error parsing timeout '%s': %s", tc.Case, tc.Args.Timeout, err.Error())
		return
	}

	genSpec := &apiextensions.JSON{Raw: jsonRes}
	timeout, err := parseTimeout(tc.Args.Timeout)

	if err != nil {
		t.Errorf("%s: error parsing timeout '%s': %s", tc.Case, tc.Args.Timeout, err.Error())
		return
	}
	testStore.Spec.Timeout = timeout
	testProv := &Webhook{}
	testGenerate(tc, t, testProv, genSpec)
}

func testGenerate(tc testCase, t *testing.T, client genv1alpha1.Generator, testStore *apiextensions.JSON) {
	secretmap, _, err := client.Generate(context.Background(), testStore, nil, "testnamespace")
	errStr := ""
	if err != nil {
		errStr = err.Error()
	}
	if (tc.Want.Err == "") != (errStr == "") || !strings.Contains(errStr, tc.Want.Err) {
		t.Errorf("%s: unexpected error: '%s' (expected '%s')", tc.Case, errStr, tc.Want.Err)
	}
	if err == nil {
		for wantkey, wantval := range tc.Want.ResultMap {
			gotval, ok := secretmap[wantkey]
			if !ok {
				t.Errorf("%s: unexpected response: wanted key '%s' not found", tc.Case, wantkey)
			} else if string(gotval) != wantval {
				t.Errorf("%s: unexpected response: key '%s' = '%s' (expected '%s')", tc.Case, wantkey, wantval, gotval)
			}
		}
	}
}

func makeGenerator(url string, args args) *genv1alpha1.Webhook {
	store := &genv1alpha1.Webhook{
		Kind:      "Webhook",
		Name:      "wehbook-store",
		Namespace: "default",
		Spec: genv1alpha1.WebhookSpec{
			URL:  url + args.URL,
			Body: args.Body,
			Headers: map[string]string{
				"Content-Type": "application.json",
				"X-SecretKey":  "{{ .remoteRef.key }}",
			},
			Result: genv1alpha1.WebhookResult{
				JSONPath: args.JSONPath,
			},
		},
	}
	return store
}

func TestGenerateConcurrentCallsDoNotShareState(t *testing.T) {
	gen := NewGenerator()
	const calls = 8
	specs := make([]*apiextensions.JSON, calls)
	for i := range calls {
		want := fmt.Sprintf("value-%d", i)
		ts := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(rw, `{"value":%q}`, want)
		}))
		t.Cleanup(ts.Close)
		raw, err := json.Marshal(makeGenerator(ts.URL, args{}))
		if err != nil {
			t.Fatal(err)
		}
		specs[i] = &apiextensions.JSON{Raw: raw}
	}

	var wg sync.WaitGroup
	for i := range calls {
		wg.Go(func() {
			for range 10 {
				data, _, err := gen.Generate(context.Background(), specs[i], nil, fmt.Sprintf("ns-%d", i))
				if err != nil {
					t.Errorf("call %d: unexpected error: %v", i, err)
					return
				}
				if got, want := string(data["value"]), fmt.Sprintf("value-%d", i); got != want {
					t.Errorf("call %d: got %q, want %q", i, got, want)
					return
				}
			}
		})
	}
	wg.Wait()
}
