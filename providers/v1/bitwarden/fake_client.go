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

package bitwarden

import (
	"context"
	"fmt"
)

// FakeClient is a mock implementation of the Bitwarden client interface.
type FakeClient struct {
	getSecretCallArguments []string
	getSecretReturnsOnCall map[int]*SecretResponse
	getSecretErrorsOnCall  map[int]error
	getSecretCalledN       int

	deleteSecretCallArguments [][]string
	deleteSecretReturnsOnCall map[int]*SecretsDeleteResponse
	deleteSecretCalledN       int

	createSecretCallArguments []SecretCreateRequest
	createSecretReturnsOnCall map[int]*SecretResponse
	createSecretCalledN       int

	updateSecretCallArguments []SecretPutRequest
	updateSecretReturnsOnCall map[int]*SecretResponse
	updateSecretCalledN       int

	listSecretsCallArguments []string
	listSecretsReturnsOnCall map[int]*SecretIdentifiersResponse
	listSecretsCalledN       int
}

// GetSecretReturnsOnCallN sets up the mock to return a specific response for GetSecret on the Nth call.
func (c *FakeClient) GetSecretReturnsOnCallN(call int, ret *SecretResponse) {
	if c.getSecretReturnsOnCall == nil {
		c.getSecretReturnsOnCall = make(map[int]*SecretResponse)
	}

	c.getSecretReturnsOnCall[call] = ret
}

// GetSecretErrorsOnCallN sets up the mock to return an error for GetSecret on the Nth call.
func (c *FakeClient) GetSecretErrorsOnCallN(call int, err error) {
	if c.getSecretErrorsOnCall == nil {
		c.getSecretErrorsOnCall = make(map[int]error)
	}

	c.getSecretErrorsOnCall[call] = err
}

// GetSecret retrieves a secret from the mock client.
func (c *FakeClient) GetSecret(_ context.Context, id string) (*SecretResponse, error) {
	if err, ok := c.getSecretErrorsOnCall[c.getSecretCalledN]; ok {
		c.getSecretCallArguments = append(c.getSecretCallArguments, id)
		c.getSecretCalledN++
		return nil, err
	}

	ret, ok := c.getSecretReturnsOnCall[c.getSecretCalledN]
	if !ok {
		return nil, fmt.Errorf("get secret no canned responses set for call %d", c.getSecretCalledN)
	}

	c.getSecretCallArguments = append(c.getSecretCallArguments, id)
	c.getSecretCalledN++
	return ret, nil
}

// DeleteSecretReturnsOnCallN sets up the mock to return a specific response for DeleteSecret on the Nth call.
func (c *FakeClient) DeleteSecretReturnsOnCallN(call int, ret *SecretsDeleteResponse) {
	if c.deleteSecretReturnsOnCall == nil {
		c.deleteSecretReturnsOnCall = make(map[int]*SecretsDeleteResponse)
	}

	c.deleteSecretReturnsOnCall[call] = ret
}

// DeleteSecret deletes secrets from the mock client.
func (c *FakeClient) DeleteSecret(_ context.Context, ids []string) (*SecretsDeleteResponse, error) {
	ret, ok := c.deleteSecretReturnsOnCall[c.deleteSecretCalledN]
	if !ok {
		return nil, fmt.Errorf("delete secret no canned responses set for call %d", c.deleteSecretCalledN)
	}

	c.deleteSecretCalledN++
	c.deleteSecretCallArguments = append(c.deleteSecretCallArguments, ids)
	return ret, nil
}

// CreateSecretReturnsOnCallN sets up the mock to return a specific response for CreateSecret on the Nth call.
func (c *FakeClient) CreateSecretReturnsOnCallN(call int, ret *SecretResponse) {
	if c.createSecretReturnsOnCall == nil {
		c.createSecretReturnsOnCall = make(map[int]*SecretResponse)
	}

	c.createSecretReturnsOnCall[call] = ret
}

// CreateSecret creates a new secret in the mock client.
func (c *FakeClient) CreateSecret(_ context.Context, secret SecretCreateRequest) (*SecretResponse, error) {
	ret, ok := c.createSecretReturnsOnCall[c.createSecretCalledN]
	if !ok {
		return nil, fmt.Errorf("create secret no canned responses set for call %d", c.createSecretCalledN)
	}

	c.createSecretCalledN++
	c.createSecretCallArguments = append(c.createSecretCallArguments, secret)
	return ret, nil
}

// UpdateSecretReturnsOnCallN sets up the mock to return a specific response for UpdateSecret on the Nth call.
func (c *FakeClient) UpdateSecretReturnsOnCallN(call int, ret *SecretResponse) {
	if c.updateSecretReturnsOnCall == nil {
		c.updateSecretReturnsOnCall = make(map[int]*SecretResponse)
	}

	c.updateSecretReturnsOnCall[call] = ret
}

// UpdateSecret updates an existing secret in the mock client.
func (c *FakeClient) UpdateSecret(_ context.Context, secret SecretPutRequest) (*SecretResponse, error) {
	ret, ok := c.updateSecretReturnsOnCall[c.updateSecretCalledN]
	if !ok {
		return nil, fmt.Errorf("secret update no canned responses set for call %d", c.updateSecretCalledN)
	}

	c.updateSecretCalledN++
	c.updateSecretCallArguments = append(c.updateSecretCallArguments, secret)
	return ret, nil
}

// ListSecretReturnsOnCallN sets up the mock to return a specific response for ListSecrets on the Nth call.
func (c *FakeClient) ListSecretReturnsOnCallN(call int, ret *SecretIdentifiersResponse) {
	if c.listSecretsReturnsOnCall == nil {
		c.listSecretsReturnsOnCall = make(map[int]*SecretIdentifiersResponse)
	}

	c.listSecretsReturnsOnCall[call] = ret
}

// ListSecrets lists secrets from the mock client.
func (c *FakeClient) ListSecrets(_ context.Context, organizationID string) (*SecretIdentifiersResponse, error) {
	ret, ok := c.listSecretsReturnsOnCall[c.listSecretsCalledN]
	if !ok {
		return nil, fmt.Errorf("secret list no canned responses set for call %d", c.listSecretsCalledN)
	}

	c.listSecretsCalledN++
	c.listSecretsCallArguments = append(c.listSecretsCallArguments, organizationID)
	return ret, nil
}
