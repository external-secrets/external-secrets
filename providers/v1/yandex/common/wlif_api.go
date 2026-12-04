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

package ydxcommon

import (
	"errors"
	"fmt"
	"os"
)

const (
	workloadIdentityAPIEndpointEnv = "YANDEX_WLIF_API_ENDPOINT"
	workloadIdentityAPICAFileEnv   = "YANDEX_WLIF_API_CA_FILE"
	defaultAPIEndpoint             = "api.cloud.yandex.net:443"
)

// The discovery service receives the IAM token and supplies the addresses of the
// data services. Only the operator may choose this endpoint and its trust roots.
func configureWorkloadIdentityAPI(input *SecretsClientInput) ([]byte, error) {
	trustedEndpoint := os.Getenv(workloadIdentityAPIEndpointEnv)
	if trustedEndpoint == "" {
		trustedEndpoint = defaultAPIEndpoint
	}
	if input.APIEndpoint != "" && input.APIEndpoint != trustedEndpoint {
		return nil, fmt.Errorf("Yandex auth.jwt requires apiEndpoint to match the controller's trusted endpoint (%s)", workloadIdentityAPIEndpointEnv)
	}
	if input.CACertificate != nil {
		return nil, fmt.Errorf("Yandex auth.jwt requires controller-managed CA certificates; configure %s instead of caProvider", workloadIdentityAPICAFileEnv)
	}
	input.APIEndpoint = trustedEndpoint
	path := os.Getenv(workloadIdentityAPICAFileEnv)
	if path == "" {
		return nil, nil
	}
	pem, err := os.ReadFile(path) // #nosec G304 G703 -- Only the controller administrator can set the CA file path.
	if err != nil {
		return nil, fmt.Errorf("read Yandex workload identity API CA: %w", err)
	}
	if len(pem) == 0 {
		return nil, errors.New("Yandex workload identity API CA file is empty")
	}
	return pem, nil
}
