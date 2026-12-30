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

package externalsecret

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/external-secrets/external-secrets/pkg/controllers/externalsecret/target"
	"github.com/external-secrets/external-secrets/pkg/controllers/externalsecret/validatingclient"
	ctrlutil "github.com/external-secrets/external-secrets/pkg/controllers/util"
)

// The ExternalSecret's annotations reach a Secret that keeps its type, so the rule has to
// see the object that is about to be written.
func TestValidatingClientRejectsRetainedTypeWithExternalSecretAnnotation(t *testing.T) {
	_ = esv1.AddToScheme(scheme.Scheme)
	r := &Reconciler{
		Renderer: testRenderer,
		Client:   fakeclient.NewClientBuilder().WithScheme(scheme.Scheme).Build(),
		Scheme:   scheme.Scheme,
	}
	es := &esv1.ExternalSecret{
		Name:      "test-es",
		Namespace: "default",
		Annotations: map[string]string{
			v1.ServiceAccountNameKey: "service-account",
		},
		Spec: esv1.ExternalSecretSpec{
			Target: esv1.ExternalSecretTarget{
				CreationPolicy: esv1.CreatePolicyMerge,
			},
		},
	}
	secret := &v1.Secret{
		Name:      "test-secret",
		Namespace: "default",
		Type:      v1.SecretTypeServiceAccountToken,
		Data:      map[string][]byte{},
	}

	built, err := target.BuildSecret(r.Scheme, es, secret, nil, nil, nil, nil)
	require.NoError(t, err)
	err = validatingclient.New(r.Client).Update(context.Background(), built, secretIdentity("default", "test-secret"))
	require.ErrorIs(t, err, validatingclient.ErrServiceAccountTokenSecret)
}

func TestSecretTemplateRejectsPathStyleTemplateFromTarget(t *testing.T) {
	tests := []struct {
		name   string
		target string
	}{
		{name: "type", target: "type"},
		{name: "nested annotations path", target: "metadata.annotations"},
		{name: "mixed case nested annotations path", target: "Metadata.Annotations"},
		{name: "immutable", target: "immutable"},
		{name: "owner references", target: "metadata.ownerReferences"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_ = esv1.AddToScheme(scheme.Scheme)
			r := &Reconciler{
				Renderer: testRenderer,
				Client:   fakeclient.NewClientBuilder().WithScheme(scheme.Scheme).Build(),
				Scheme:   scheme.Scheme,
			}

			literal := "kubernetes.io/service-account-token"
			es := &esv1.ExternalSecret{
				Name: "test-es", Namespace: "default",
				Spec: esv1.ExternalSecretSpec{
					Target: esv1.ExternalSecretTarget{
						Name: "test-secret",
						Template: &esv1.ExternalSecretTemplate{
							EngineVersion: esv1.TemplateEngineV2,
							Metadata: esv1.ExternalSecretTemplateMetadata{
								Annotations: map[string]string{
									v1.ServiceAccountNameKey: "victim-sa",
								},
							},
							TemplateFrom: []esv1.TemplateFrom{
								{Literal: &literal, Target: tt.target},
							},
						},
					},
				},
			}

			// Load refuses the target before anything renders, so no Secret is built.
			_, err := r.evaluate(context.Background(), es, r.secretTemplates(es, &v1.Secret{}))

			require.ErrorIs(t, err, errTemplate)
			assert.Equal(t, "the kind of target does not accept this template target at spec.target.template.templateFrom[0].target", ctrlutil.SafeMessage(err))
		})
	}
}

// A privileged Secret is refused on the object that is about to be written, whichever part
// of the template made it privileged.
func TestValidatingClientRejectsPrivilegedTemplate(t *testing.T) {
	literal := v1.ServiceAccountNameKey + ": kube-system-admin-sa"
	tests := []struct {
		name     string
		template *esv1.ExternalSecretTemplate
		wantErr  error
	}{
		{
			name: "service account token type with a service account annotation",
			template: &esv1.ExternalSecretTemplate{
				EngineVersion: esv1.TemplateEngineV2,
				Type:          v1.SecretTypeServiceAccountToken,
				Metadata: esv1.ExternalSecretTemplateMetadata{
					Annotations: map[string]string{
						v1.ServiceAccountNameKey: "kube-system-admin-sa",
					},
				},
			},
			wantErr: validatingclient.ErrServiceAccountTokenSecret,
		},
		{
			name: "service account token type with a templateFrom annotations target",
			template: &esv1.ExternalSecretTemplate{
				EngineVersion: esv1.TemplateEngineV2,
				Type:          v1.SecretTypeServiceAccountToken,
				TemplateFrom: []esv1.TemplateFrom{
					{Literal: &literal, Target: esv1.TemplateTargetAnnotations},
				},
			},
			wantErr: validatingclient.ErrServiceAccountTokenSecret,
		},
		{
			name: "bootstrap token type",
			template: &esv1.ExternalSecretTemplate{
				EngineVersion: esv1.TemplateEngineV2,
				Type:          v1.SecretTypeBootstrapToken,
			},
			wantErr: validatingclient.ErrBootstrapTokenSecret,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_ = esv1.AddToScheme(scheme.Scheme)
			kube := fakeclient.NewClientBuilder().WithScheme(scheme.Scheme).Build()

			es := &esv1.ExternalSecret{
				Name: "test-es", Namespace: "default",
				Spec: esv1.ExternalSecretSpec{
					Target: esv1.ExternalSecretTarget{
						Name:     "test-secret",
						Template: tt.template,
					},
				},
			}

			built, err := characterizationBuildSecret(t, es, nil)
			require.NoError(t, err)
			err = validatingclient.New(kube).Create(context.Background(), built, secretIdentity("default", "test-secret"))

			require.ErrorIs(t, err, tt.wantErr)
			require.Error(t, kube.Get(context.Background(), client.ObjectKeyFromObject(built), &v1.Secret{}), "nothing is written")
		})
	}
}

func TestSecretTemplateAllowsWellKnownTemplateFromTargets(t *testing.T) {
	dataLiteral := "greeting: hello"
	annotationLiteral := "team: platform"
	es := &esv1.ExternalSecret{
		Name: "test-es", Namespace: "default",
		Spec: esv1.ExternalSecretSpec{
			Target: esv1.ExternalSecretTarget{
				Name: "test-secret",
				Template: &esv1.ExternalSecretTemplate{
					EngineVersion: esv1.TemplateEngineV2,
					TemplateFrom: []esv1.TemplateFrom{
						{Literal: &dataLiteral, Target: "data"},
						{Literal: &annotationLiteral, Target: esv1.TemplateTargetAnnotations},
					},
				},
			},
		},
	}

	secret, err := characterizationBuildSecret(t, es, nil)
	require.NoError(t, err)
	assert.Equal(t, []byte("hello"), secret.Data["greeting"])
	assert.Equal(t, "platform", secret.Annotations["team"])
}
