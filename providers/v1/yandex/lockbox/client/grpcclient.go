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

package client

import (
	"context"

	api "github.com/yandex-cloud/go-genproto/yandex/cloud/lockbox/v1"
	lockboxsdk "github.com/yandex-cloud/go-sdk/services/lockbox/v1"
	ycsdk "github.com/yandex-cloud/go-sdk/v2"

	ydxcommon "github.com/external-secrets/external-secrets/providers/v1/yandex/common"
)

// Real/gRPC implementation of LockboxClient.
type grpcLockboxClient struct {
	sdk                  *ycsdk.SDK
	lockboxPayloadClient lockboxsdk.PayloadClient
}

// NewGrpcLockboxClient creates a new LockboxClient.
func NewGrpcLockboxClient(ctx context.Context, apiEndpoint string, creds ydxcommon.Credentials, caCertificate []byte) (LockboxClient, error) {
	sdk, err := ydxcommon.NewSDK(ctx, apiEndpoint, creds, caCertificate)
	if err != nil {
		return nil, err
	}
	return &grpcLockboxClient{sdk, lockboxsdk.NewPayloadClient(sdk)}, nil
}

func (c *grpcLockboxClient) GetPayloadEntries(ctx context.Context, secretID, versionID string) ([]*api.Payload_Entry, error) {
	payload, err := c.lockboxPayloadClient.Get(
		ctx,
		&api.GetPayloadRequest{
			SecretId:  secretID,
			VersionId: versionID,
		},
	)
	if err != nil {
		return nil, err
	}
	return payload.Entries, nil
}

func (c *grpcLockboxClient) GetExPayload(ctx context.Context, folderID, name, versionID string) (map[string][]byte, error) {
	request := &api.GetExRequest{
		Identifier: &api.GetExRequest_FolderAndName{
			FolderAndName: &api.FolderAndName{
				FolderId:   folderID,
				SecretName: name,
			},
		},
		VersionId: versionID,
	}

	response, err := c.lockboxPayloadClient.GetEx(ctx, request)
	if err != nil {
		return nil, err
	}

	return response.Entries, nil
}

func (c *grpcLockboxClient) Close(ctx context.Context) error {
	return c.sdk.Shutdown(ctx)
}
