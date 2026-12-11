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

// Package ecr provides functionality for generating authentication tokens for AWS Elastic Container Registry.
package ecr

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/aws/aws-sdk-go-v2/service/ecrpublic"
	"github.com/aws/aws-sdk-go-v2/service/signin"
	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	genv1alpha1 "github.com/external-secrets/external-secrets/apis/generators/v1alpha1"
	awsauth "github.com/external-secrets/external-secrets/providers/v1/aws/auth"
)

type ecrAPI interface {
	GetAuthorizationToken(ctx context.Context, params *ecr.GetAuthorizationTokenInput, optFuncs ...func(*ecr.Options)) (*ecr.GetAuthorizationTokenOutput, error)
}

type ecrPublicAPI interface {
	GetAuthorizationToken(ctx context.Context, params *ecrpublic.GetAuthorizationTokenInput, optFuncs ...func(*ecrpublic.Options)) (*ecrpublic.GetAuthorizationTokenOutput, error)
}

type signinAPI interface {
	CreateBearerToken(ctx context.Context, params *signin.CreateBearerTokenInput, optFuncs ...func(*signin.Options)) (*signin.CreateBearerTokenOutput, error)
}

// newSession builds the AWS config. It is a variable so tests can avoid
// reading the real AWS configuration of the machine they run on.
var newSession = func(ctx context.Context, auth esv1.AWSAuth, role, region string, kube client.Client, namespace string) (*aws.Config, error) {
	return awsauth.NewGeneratorSession(ctx, auth, role, region, kube, namespace, awsauth.DefaultSTSProvider, awsauth.DefaultJWTProvider)
}

// Generator implements ECR token generation functionality.
type Generator struct{}

const (
	errNoSpec          = "no config spec provided"
	errParseSpec       = "unable to parse spec: %w"
	errCreateSess      = "unable to create aws session: %w"
	errGetPrivateToken = "unable to get authorization token: %w"
	errGetPublicToken  = "unable to get public authorization token: %w"
	errGetGlobalToken  = "unable to get global authorization token: %w"

	tokenTypeRegional = "regional"
	tokenTypeGlobal   = "global"

	// globalTokenResource is the resource the Sign-In token is requested for.
	globalTokenResource = "ecr.amazonaws.com"
	// globalTokenGrantType is the only grant type CreateBearerToken accepts.
	globalTokenGrantType = "client_credentials"
	// globalTokenUsername is the registry username for bearer tokens.
	globalTokenUsername = "AWS"

	minGlobalTokenDuration = 5 * time.Minute
	maxGlobalTokenDuration = 12 * time.Hour
)

// Generate creates an authentication token for AWS ECR.
func (g *Generator) Generate(ctx context.Context, jsonSpec *apiextensions.JSON, kube client.Client, namespace string) (map[string][]byte, genv1alpha1.GeneratorProviderState, error) {
	return g.generate(ctx, jsonSpec, kube, namespace, ecrPrivateFactory, ecrPublicFactory, signinFactory)
}

// Cleanup performs any necessary cleanup after token generation.
func (g *Generator) Cleanup(_ context.Context, _ *apiextensions.JSON, _ genv1alpha1.GeneratorProviderState, _ client.Client, _ string) error {
	return nil
}

func (g *Generator) generate(
	ctx context.Context,
	jsonSpec *apiextensions.JSON,
	kube client.Client,
	namespace string,
	ecrPrivateFunc ecrPrivateFactoryFunc,
	ecrPublicFunc ecrPublicFactoryFunc,
	signinFunc signinFactoryFunc,
) (map[string][]byte, genv1alpha1.GeneratorProviderState, error) {
	if jsonSpec == nil {
		return nil, nil, errors.New(errNoSpec)
	}
	res, err := parseSpec(jsonSpec.Raw)
	if err != nil {
		return nil, nil, fmt.Errorf(errParseSpec, err)
	}
	if err := validateSpec(&res.Spec); err != nil {
		return nil, nil, fmt.Errorf(errParseSpec, err)
	}
	cfg, err := newSession(
		ctx,
		esv1.AWSAuth{
			SecretRef: (*esv1.AWSAuthSecretRef)(res.Spec.Auth.SecretRef),
			JWTAuth:   (*esv1.AWSJWTAuth)(res.Spec.Auth.JWTAuth),
		},
		res.Spec.Role,
		res.Spec.Region,
		kube,
		namespace)
	if err != nil {
		return nil, nil, fmt.Errorf(errCreateSess, err)
	}

	if res.Spec.Scope == "public" {
		return fetchECRPublicToken(ctx, cfg, ecrPublicFunc)
	}

	if res.Spec.TokenType == tokenTypeGlobal {
		return fetchECRGlobalToken(ctx, cfg, signinFunc, res.Spec.Duration)
	}

	return fetchECRPrivateToken(ctx, cfg, ecrPrivateFunc)
}

// validateSpec rejects combinations of fields that make no sense together.
func validateSpec(spec *genv1alpha1.ECRAuthorizationTokenSpec) error {
	switch spec.TokenType {
	case "", tokenTypeRegional:
		if spec.Duration != nil {
			return errors.New("duration is only supported with tokenType global: regional tokens are always valid for 12 hours")
		}
	case tokenTypeGlobal:
		if spec.Scope == "public" {
			return errors.New("tokenType global is not supported with scope public")
		}
		if d := spec.Duration; d != nil && (d.Duration < minGlobalTokenDuration || d.Duration > maxGlobalTokenDuration) {
			return fmt.Errorf("duration must be between %s and %s, got %s", minGlobalTokenDuration, maxGlobalTokenDuration, d.Duration)
		}
	default:
		return fmt.Errorf("unknown tokenType %q: must be %q or %q", spec.TokenType, tokenTypeRegional, tokenTypeGlobal)
	}
	return nil
}

// fetchECRGlobalToken requests a token valid for every ECR private registry in the
// partition from the AWS Sign-In CreateBearerToken API.
func fetchECRGlobalToken(ctx context.Context, cfg *aws.Config, signinFunc signinFactoryFunc, duration *metav1.Duration) (map[string][]byte, genv1alpha1.GeneratorProviderState, error) {
	in := &signin.CreateBearerTokenInput{
		GrantType: aws.String(globalTokenGrantType),
		Resource:  aws.String(globalTokenResource),
	}
	if duration != nil {
		in.DurationSeconds = aws.Int32(int32(duration.Duration / time.Second)) //nolint:gosec // bounded by validateSpec
	}
	// ExpiresIn counts from when the token was issued, which is somewhere between
	// now and the response arriving. Measure from before the request so latency
	// can only make expires_at earlier, never later than the real expiry.
	requestedAt := time.Now()
	out, err := signinFunc(cfg).CreateBearerToken(ctx, in)
	if err != nil {
		return nil, nil, fmt.Errorf(errGetGlobalToken, err)
	}
	if out.AccessToken == nil || *out.AccessToken == "" || out.ExpiresIn == nil {
		return nil, nil, errors.New("unexpected response from CreateBearerToken: missing access token or expiry")
	}

	exp := requestedAt.UTC().Add(time.Duration(*out.ExpiresIn) * time.Second).Unix()
	// There is no proxy_endpoint: the token is not tied to a registry,
	// use {account}.dkr.ecr.{region}.amazonaws.com.
	return map[string][]byte{
		"username":   []byte(globalTokenUsername),
		"password":   []byte(*out.AccessToken),
		"expires_at": []byte(strconv.FormatInt(exp, 10)),
	}, nil, nil
}

func fetchECRPrivateToken(ctx context.Context, cfg *aws.Config, ecrPrivateFunc ecrPrivateFactoryFunc) (map[string][]byte, genv1alpha1.GeneratorProviderState, error) {
	client := ecrPrivateFunc(cfg)
	out, err := client.GetAuthorizationToken(ctx, &ecr.GetAuthorizationTokenInput{})
	if err != nil {
		return nil, nil, fmt.Errorf(errGetPrivateToken, err)
	}
	if len(out.AuthorizationData) != 1 {
		return nil, nil, fmt.Errorf("unexpected number of authorization tokens. expected 1, found %d", len(out.AuthorizationData))
	}

	// AuthorizationToken is base64 encoded {username}:{password} string
	decodedToken, err := base64.StdEncoding.DecodeString(*out.AuthorizationData[0].AuthorizationToken)
	if err != nil {
		return nil, nil, err
	}
	parts := strings.Split(string(decodedToken), ":")
	if len(parts) != 2 {
		return nil, nil, errors.New("unexpected token format")
	}

	exp := out.AuthorizationData[0].ExpiresAt.UTC().Unix()
	return map[string][]byte{
		"username":       []byte(parts[0]),
		"password":       []byte(parts[1]),
		"proxy_endpoint": []byte(*out.AuthorizationData[0].ProxyEndpoint),
		"expires_at":     []byte(strconv.FormatInt(exp, 10)),
	}, nil, nil
}

func fetchECRPublicToken(ctx context.Context, cfg *aws.Config, ecrPublicFunc ecrPublicFactoryFunc) (map[string][]byte, genv1alpha1.GeneratorProviderState, error) {
	client := ecrPublicFunc(cfg)
	out, err := client.GetAuthorizationToken(ctx, &ecrpublic.GetAuthorizationTokenInput{})
	if err != nil {
		return nil, nil, fmt.Errorf(errGetPublicToken, err)
	}

	decodedToken, err := base64.StdEncoding.DecodeString(*out.AuthorizationData.AuthorizationToken)
	if err != nil {
		return nil, nil, err
	}
	parts := strings.Split(string(decodedToken), ":")
	if len(parts) != 2 {
		return nil, nil, errors.New("unexpected token format")
	}

	exp := out.AuthorizationData.ExpiresAt.UTC().Unix()
	return map[string][]byte{
		"username":   []byte(parts[0]),
		"password":   []byte(parts[1]),
		"expires_at": []byte(strconv.FormatInt(exp, 10)),
	}, nil, nil
}

type ecrPrivateFactoryFunc func(aws *aws.Config) ecrAPI
type ecrPublicFactoryFunc func(aws *aws.Config) ecrPublicAPI
type signinFactoryFunc func(aws *aws.Config) signinAPI

func signinFactory(cfg *aws.Config) signinAPI {
	return signin.NewFromConfig(*cfg)
}

func ecrPrivateFactory(cfg *aws.Config) ecrAPI {
	return ecr.NewFromConfig(*cfg, func(o *ecr.Options) {
		o.EndpointResolverV2 = ecrCustomEndpointResolver{}
	})
}

func ecrPublicFactory(cfg *aws.Config) ecrPublicAPI {
	return ecrpublic.NewFromConfig(*cfg, func(o *ecrpublic.Options) {
		o.EndpointResolverV2 = ecrPublicCustomEndpointResolver{}
	})
}

func parseSpec(data []byte) (*genv1alpha1.ECRAuthorizationToken, error) {
	var spec genv1alpha1.ECRAuthorizationToken
	err := yaml.Unmarshal(data, &spec)
	return &spec, err
}

// NewGenerator creates a new Generator instance.
func NewGenerator() genv1alpha1.Generator {
	return &Generator{}
}

// Kind returns the generator kind.
func Kind() string {
	return string(genv1alpha1.GeneratorKindECRAuthorizationToken)
}
