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

package akeyless

import (
	"context"
	"errors"
	"fmt"
	"time"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/external-secrets/external-secrets/runtime/esutils/resolvers"
)

const (
	errFetchAccessIDSecret         = "could not fetch accessID secret: %w"
	errFetchAccessTypeSecret       = "could not fetch AccessType secret: %w"
	errFetchAccessTypeParamSecret  = "could not fetch AccessTypeParam secret: %w"
	errMissingSAK                  = "missing SecretAccessKey"
	errMissingAKID                 = "missing AccessKeyID"
	errMissingAccessTypeParam      = "missing AccessTypeParam for Akeyless access key auth"
	errMissingJWT                  = "missing JWT for Akeyless jwt auth"
	errMissingJWTAccessID          = "missing AccessID for Akeyless jwtAuth"
	errJWTAuthTokenSource          = "jwtAuth requires exactly one of secretRef or serviceAccountRef"
	errJWTAuthBothTokenSources     = "jwtAuth: secretRef and serviceAccountRef are mutually exclusive"
	errJWTAuthMissingSecretName    = "jwtAuth.secretRef.name must be set"
	errJWTAuthMissingSAName        = "jwtAuth.serviceAccountRef.name must be set"
	errJWTAuthMissingAudiences     = "jwtAuth.serviceAccountRef.audiences must be set to the Akeyless auth method audience"
	errJWTAuthExpirationWithoutSA  = "jwtAuth.expirationSeconds only applies to serviceAccountRef"
	errMultipleAkeylessAuthMethods = "only one of kubernetesAuth or jwtAuth may be set"
	warnJWTAuthIgnoresSecretRef    = "authSecretRef.secretRef is ignored because jwtAuth is set"
	warnJWTAuthIgnoresSA           = "authSecretRef.serviceAccountRef is ignored because jwtAuth is set"

	akeylessJWTAccessType = "jwt"
	defaultJWTTokenTTL    = int64(600)
)

func (a *akeylessBase) TokenFromSecretRef(ctx context.Context) (string, error) {
	token, _, err := a.tokenWithExpiry(ctx)
	return token, err
}

func (a *akeylessBase) tokenWithExpiry(ctx context.Context) (string, time.Time, error) {
	prov, err := GetAKeylessProvider(a.store)
	if err != nil {
		return "", time.Time{}, err
	}

	if prov.Auth.KubernetesAuth != nil {
		auth := prov.Auth.KubernetesAuth
		return a.authenticate(ctx, auth.AccessID, "k8s", auth.K8sConfName, prov.Auth)
	}

	if prov.Auth.JWTAuth != nil {
		return a.tokenFromJWTAuth(ctx, prov.Auth.JWTAuth)
	}

	accessID, err := resolvers.SecretKeyRef(
		ctx,
		a.kube,
		a.storeKind,
		a.namespace,
		&prov.Auth.SecretRef.AccessID,
	)
	if err != nil {
		return "", time.Time{}, fmt.Errorf(errFetchAccessIDSecret, err)
	}
	accessType, err := resolvers.SecretKeyRef(
		ctx,
		a.kube,
		a.storeKind,
		a.namespace,
		&prov.Auth.SecretRef.AccessType,
	)
	if err != nil {
		return "", time.Time{}, fmt.Errorf(errFetchAccessTypeSecret, err)
	}

	var accessTypeParam string
	if prov.Auth.SecretRef.AccessTypeParam.Name != "" {
		accessTypeParam, err = resolvers.SecretKeyRef(
			ctx,
			a.kube,
			a.storeKind,
			a.namespace,
			&prov.Auth.SecretRef.AccessTypeParam,
		)
		if err != nil {
			return "", time.Time{}, fmt.Errorf(errFetchAccessTypeParamSecret, err)
		}
	}

	if accessID == "" {
		return "", time.Time{}, errors.New(errMissingSAK)
	}
	if accessType == "" {
		return "", time.Time{}, errors.New(errMissingAKID)
	}
	if (accessType == "api_key" || accessType == "access_key") && accessTypeParam == "" {
		return "", time.Time{}, errors.New(errMissingAccessTypeParam)
	}
	if accessType == akeylessJWTAccessType && accessTypeParam == "" {
		return "", time.Time{}, errors.New(errMissingJWT)
	}

	return a.authenticate(ctx, accessID, accessType, accessTypeParam, prov.Auth)
}

func (a *akeylessBase) tokenFromJWTAuth(ctx context.Context, jwtAuth *esv1.AkeylessJWTAuth) (string, time.Time, error) {
	if jwtAuth.AccessID == "" {
		return "", time.Time{}, errors.New(errMissingJWTAccessID)
	}
	jwtToken, err := a.resolveJWTAuthToken(ctx, jwtAuth)
	if err != nil {
		return "", time.Time{}, err
	}
	return a.authenticate(ctx, jwtAuth.AccessID, akeylessJWTAccessType, jwtToken, nil)
}

func (a *akeylessBase) resolveJWTAuthToken(ctx context.Context, jwtAuth *esv1.AkeylessJWTAuth) (string, error) {
	hasSecret := jwtAuth.SecretRef != nil
	hasSA := jwtAuth.ServiceAccountRef != nil
	switch {
	case hasSecret && hasSA:
		return "", errors.New(errJWTAuthBothTokenSources)
	case hasSecret:
		tokenRef := jwtAuth.SecretRef
		if tokenRef.Key == "" {
			tokenRef = jwtAuth.SecretRef.DeepCopy()
			tokenRef.Key = "token"
		}
		jwt, err := resolvers.SecretKeyRef(ctx, a.kube, a.storeKind, a.namespace, tokenRef)
		if err != nil {
			return "", fmt.Errorf("could not fetch jwtAuth secretRef: %w", err)
		}
		if jwt == "" {
			return "", errors.New(errMissingJWT)
		}
		return jwt, nil
	case hasSA:
		return a.jwtFromServiceAccountRef(ctx, jwtAuth)
	default:
		return "", errors.New(errJWTAuthTokenSource)
	}
}

func (a *akeylessBase) jwtFromServiceAccountRef(ctx context.Context, jwtAuth *esv1.AkeylessJWTAuth) (string, error) {
	// Without an audience TokenRequest scopes the token to the API server,
	// which would let a leaked token be used against the cluster.
	if len(jwtAuth.ServiceAccountRef.Audiences) == 0 {
		return "", errors.New(errJWTAuthMissingAudiences)
	}
	exp := defaultJWTTokenTTL
	if jwtAuth.ExpirationSeconds != nil && *jwtAuth.ExpirationSeconds > 0 {
		exp = *jwtAuth.ExpirationSeconds
	}
	jwt, err := a.getJWTfromServiceAccountToken(ctx, *jwtAuth.ServiceAccountRef, nil, exp)
	if err != nil {
		return "", err
	}
	if jwt == "" {
		return "", errors.New(errMissingJWT)
	}
	return jwt, nil
}
