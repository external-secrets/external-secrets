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
	"context"
	"crypto/sha256"
	"fmt"

	ycsdk "github.com/yandex-cloud/go-sdk"
	"github.com/yandex-cloud/go-sdk/iamkey"
)

var _ Creator = (*AuthorizedKey)(nil)

// AuthorizedKey obtains IAM tokens with a service account authorized key.
type AuthorizedKey struct {
	APIEndpoint   string
	CACertificate []byte
	Key           *iamkey.Key
}

type authorizedKeyCacheKey struct {
	apiEndpoint      string
	caHash           [sha256.Size]byte
	keyID            string
	serviceAccountID string
	privateKeyHash   [sha256.Size]byte
}

// CacheKey identifies the key material and the API trust scope without storing the private key.
func (c *AuthorizedKey) CacheKey() CacheKey {
	return authorizedKeyCacheKey{
		apiEndpoint:      c.APIEndpoint,
		caHash:           sha256.Sum256(c.CACertificate),
		keyID:            c.Key.GetId(),
		serviceAccountID: c.Key.GetServiceAccountId(),
		privateKeyHash:   sha256.Sum256([]byte(c.Key.GetPrivateKey())),
	}
}

// Create exchanges the authorized key for a new IAM token.
func (c *AuthorizedKey) Create(ctx context.Context) (*Token, error) {
	credentials, err := ycsdk.ServiceAccountKey(c.Key)
	if err != nil {
		return nil, err
	}
	return newSDKToken(ctx, c.APIEndpoint, c.CACertificate, credentials)
}

func (k authorizedKeyCacheKey) String() string {
	return fmt.Sprintf("authorized key %s of service account %s", k.keyID, k.serviceAccountID)
}
