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

	"github.com/yandex-cloud/go-sdk/v2/credentials"
	"github.com/yandex-cloud/go-sdk/v2/pkg/authentication"
	"github.com/yandex-cloud/go-sdk/v2/pkg/iamkey"
	"github.com/yandex-cloud/go-sdk/v2/pkg/transport"
	iamsdk "github.com/yandex-cloud/go-sdk/v2/services/iam/v1"
	"go.uber.org/zap"
)

var _ Creator = (*AuthorizedKey)(nil)

// AuthorizedKey obtains IAM tokens with a service account authorized key.
type AuthorizedKey struct {
	Connector transport.Connector
	Key       *iamkey.Key
}

type authorizedKeyCacheKey struct {
	keyID            string
	serviceAccountID string
	privateKeyHash   [sha256.Size]byte
}

// CacheKey identifies the key material without storing the private key.
func (c *AuthorizedKey) CacheKey() CacheKey {
	return authorizedKeyCacheKey{
		keyID:            c.Key.GetId(),
		serviceAccountID: c.Key.GetServiceAccountId(),
		privateKeyHash:   sha256.Sum256([]byte(c.Key.GetPrivateKey())),
	}
}

// Create exchanges the authorized key for a new IAM token.
func (c *AuthorizedKey) Create(ctx context.Context) (*Token, error) {
	creds, err := credentials.ServiceAccountKey(c.Key)
	if err != nil {
		return nil, err
	}
	iamToken, err := authentication.NewAuthenticator(zap.NewNop(), creds, iamsdk.NewIamTokenClient(c.Connector)).CreateIAMToken(ctx)
	if err != nil {
		return nil, err
	}
	return &Token{Token: iamToken.GetIamToken(), ExpiresAt: iamToken.GetExpiresAt()}, nil
}

func (k authorizedKeyCacheKey) String() string {
	return fmt.Sprintf("authorized key %s of service account %s", k.keyID, k.serviceAccountID)
}
