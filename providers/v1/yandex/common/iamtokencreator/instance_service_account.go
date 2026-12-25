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

	ycsdk "github.com/yandex-cloud/go-sdk"
)

var _ Creator = (*InstanceServiceAccount)(nil)

// InstanceServiceAccount obtains IAM tokens for the service account of the compute instance.
type InstanceServiceAccount struct{}

type instanceServiceAccountCacheKey struct{}

// CacheKey returns the same key for every store, because the instance has a single service account.
func (*InstanceServiceAccount) CacheKey() CacheKey {
	return instanceServiceAccountCacheKey{}
}

// Create obtains a new IAM token from the instance metadata service.
func (*InstanceServiceAccount) Create(ctx context.Context) (*Token, error) {
	iamToken, err := ycsdk.InstanceServiceAccount().IAMToken(ctx)
	if err != nil {
		return nil, err
	}
	return &Token{Token: iamToken.IamToken, ExpiresAt: iamToken.ExpiresAt.AsTime()}, nil
}

func (instanceServiceAccountCacheKey) String() string {
	return "instance service account"
}
