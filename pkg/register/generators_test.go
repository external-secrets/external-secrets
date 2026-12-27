//go:build all_providers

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

package register

import (
	"testing"

	"github.com/stretchr/testify/assert"

	genv1alpha1 "github.com/external-secrets/external-secrets/apis/generators/v1alpha1"
)

func TestAllGeneratorsRegistered(t *testing.T) {
	kinds := []genv1alpha1.GeneratorKind{
		genv1alpha1.GeneratorKindACRAccessToken,
		genv1alpha1.GeneratorKindBeyondtrustWorkloadCredentialsDynamicSecret,
		genv1alpha1.GeneratorKindCloudsmithAccessToken,
		genv1alpha1.GeneratorKindECRAuthorizationToken,
		genv1alpha1.GeneratorKindFake,
		genv1alpha1.GeneratorKindGCRAccessToken,
		genv1alpha1.GeneratorKindGithubAccessToken,
		genv1alpha1.GeneratorKindGitlabDeployToken,
		genv1alpha1.GeneratorKindGrafana,
		genv1alpha1.GeneratorKindMFA,
		genv1alpha1.GeneratorKindPassword,
		genv1alpha1.GeneratorKindQuayAccessToken,
		genv1alpha1.GeneratorKindSSHKey,
		genv1alpha1.GeneratorKindSTSSessionToken,
		genv1alpha1.GeneratorKindUUID,
		genv1alpha1.GeneratorKindVaultDynamicSecret,
		genv1alpha1.GeneratorKindWebhook,
	}
	for _, kind := range kinds {
		t.Run(string(kind), func(t *testing.T) {
			_, ok := genv1alpha1.GetGeneratorByName(string(kind))
			assert.True(t, ok)
		})
	}
}
