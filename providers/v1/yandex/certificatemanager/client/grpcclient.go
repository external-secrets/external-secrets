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

	api "github.com/yandex-cloud/go-genproto/yandex/cloud/certificatemanager/v1"
	certificatemanagersdk "github.com/yandex-cloud/go-sdk/services/certificatemanager/v1"
	ycsdk "github.com/yandex-cloud/go-sdk/v2"

	ydxcommon "github.com/external-secrets/external-secrets/providers/v1/yandex/common"
)

// Real/gRPC implementation of CertificateManagerClient.
type grpcCertificateManagerClient struct {
	sdk                             *ycsdk.SDK
	certificateContentServiceClient certificatemanagersdk.CertificateContentClient
}

// NewGrpcCertificateManagerClient creates a new gRPC client for Yandex Certificate Manager.
func NewGrpcCertificateManagerClient(ctx context.Context, apiEndpoint string, creds ydxcommon.Credentials, caCertificate []byte) (CertificateManagerClient, error) {
	sdk, err := ydxcommon.NewSDK(ctx, apiEndpoint, creds, caCertificate)
	if err != nil {
		return nil, err
	}
	return &grpcCertificateManagerClient{sdk, certificatemanagersdk.NewCertificateContentClient(sdk)}, nil
}

func (c *grpcCertificateManagerClient) GetCertificateContent(ctx context.Context, certificateID, versionID string) (*api.GetCertificateContentResponse, error) {
	response, err := c.certificateContentServiceClient.Get(
		ctx,
		&api.GetCertificateContentRequest{
			CertificateId: certificateID,
			VersionId:     versionID,
		},
	)
	if err != nil {
		return nil, err
	}
	return response, nil
}

func (c *grpcCertificateManagerClient) GetExCertificateContent(ctx context.Context, folderID, name, versionID string) (*api.GetExCertificateContentResponse, error) {
	response, err := c.certificateContentServiceClient.GetEx(
		ctx,
		&api.GetExCertificateContentRequest{
			Identifier: &api.GetExCertificateContentRequest_FolderAndName{
				FolderAndName: &api.FolderAndName{
					FolderId:        folderID,
					CertificateName: name,
				},
			},
			VersionId: versionID,
		},
	)
	if err != nil {
		return nil, err
	}
	return response, nil
}

func (c *grpcCertificateManagerClient) Close(ctx context.Context) error {
	return c.sdk.Shutdown(ctx)
}
