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
	"context"
	"crypto/sha256"
	"fmt"
	"sync"
	"time"

	"github.com/yandex-cloud/go-sdk/v2/pkg/transport"
	"golang.org/x/sync/singleflight"
)

const endpointDiscoveryTimeout = 3 * time.Second

// sdkCache shares one SDK per API endpoint and CA between all stores.
// It never evicts: there are few such pairs, and a read can never lose its connection.
type sdkCache struct {
	flight singleflight.Group
	sdks   sync.Map // string -> transport.Connector
}

func (c *sdkCache) getOrCreate(ctx context.Context, apiEndpoint string, ca []byte, create func(context.Context) (transport.Connector, error)) (transport.Connector, error) {
	key := fmt.Sprintf("%q/%x", apiEndpoint, sha256.Sum256(ca))
	sdk, err, _ := c.flight.Do(key, func() (any, error) {
		if sdk, ok := c.sdks.Load(key); ok {
			return sdk, nil
		}
		ctx, cancel := context.WithTimeout(ctx, endpointDiscoveryTimeout)
		defer cancel()
		sdk, err := create(ctx)
		if err != nil {
			return nil, err
		}
		c.sdks.Store(key, sdk)
		return sdk, nil
	})
	if err != nil {
		return nil, err
	}
	return sdk.(transport.Connector), nil
}
