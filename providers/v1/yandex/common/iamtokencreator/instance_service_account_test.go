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

package iamtokencreator

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/yandex-cloud/go-sdk/v2/credentials"
)

func TestInstanceServiceAccountReusesToken(t *testing.T) {
	var requests atomic.Int32
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = io.WriteString(w, `{"access_token":"instance","expires_in":43200,"token_type":"Bearer"}`)
	}))
	t.Cleanup(metadata.Close)
	t.Setenv(credentials.InstanceMetadataOverrideEnvVar, metadata.Listener.Addr().String())

	for range 3 {
		token, err := (&InstanceServiceAccount{}).Create(t.Context())
		require.NoError(t, err)
		require.Equal(t, "instance", token.Token)
	}
	require.EqualValues(t, 1, requests.Load(), "metadata requests")
}
