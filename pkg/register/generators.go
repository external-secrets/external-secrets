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
	genv1alpha1 "github.com/external-secrets/external-secrets/apis/generators/v1alpha1"
	cloudsmith "github.com/external-secrets/external-secrets/generators/v1/cloudsmith"
	fakegen "github.com/external-secrets/external-secrets/generators/v1/fake"
	githubgen "github.com/external-secrets/external-secrets/generators/v1/github"
	gitlabgen "github.com/external-secrets/external-secrets/generators/v1/gitlab"
	grafana "github.com/external-secrets/external-secrets/generators/v1/grafana"
	mfa "github.com/external-secrets/external-secrets/generators/v1/mfa"
	password "github.com/external-secrets/external-secrets/generators/v1/password"
	quay "github.com/external-secrets/external-secrets/generators/v1/quay"
	sshkey "github.com/external-secrets/external-secrets/generators/v1/sshkey"
	uuid "github.com/external-secrets/external-secrets/generators/v1/uuid"
)

func init() {
	// Register generators that do not depend on a provider
	genv1alpha1.Register(cloudsmith.Kind(), cloudsmith.NewGenerator())
	genv1alpha1.Register(fakegen.Kind(), fakegen.NewGenerator())
	genv1alpha1.Register(githubgen.Kind(), githubgen.NewGenerator())
	genv1alpha1.Register(gitlabgen.Kind(), gitlabgen.NewGenerator())
	genv1alpha1.Register(grafana.Kind(), grafana.NewGenerator())
	genv1alpha1.Register(mfa.Kind(), mfa.NewGenerator())
	genv1alpha1.Register(password.Kind(), password.NewGenerator())
	genv1alpha1.Register(quay.Kind(), quay.NewGenerator())
	genv1alpha1.Register(sshkey.Kind(), sshkey.NewGenerator())
	genv1alpha1.Register(uuid.Kind(), uuid.NewGenerator())
}
