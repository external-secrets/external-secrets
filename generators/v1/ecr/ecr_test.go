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

package ecr

import (
	"context"
	"encoding/base64"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"
	"github.com/aws/aws-sdk-go-v2/service/ecrpublic"
	ecrpublictypes "github.com/aws/aws-sdk-go-v2/service/ecrpublic/types"
	"github.com/aws/aws-sdk-go-v2/service/signin"
	v1 "k8s.io/api/core/v1"
	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
)

func TestGenerate(t *testing.T) {
	type args struct {
		ctx                  context.Context
		jsonSpec             *apiextensions.JSON
		kube                 client.Client
		namespace            string
		authTokenPrivateFunc func(*ecr.GetAuthorizationTokenInput) (*ecr.GetAuthorizationTokenOutput, error)
		authTokenPublicFunc  func(*ecrpublic.GetAuthorizationTokenInput) (*ecrpublic.GetAuthorizationTokenOutput, error)
	}
	tests := []struct {
		name    string
		g       *Generator
		args    args
		want    map[string][]byte
		wantErr bool
	}{
		{
			name: "nil spec",
			args: args{
				ctx:      context.Background(),
				jsonSpec: nil,
			},
			wantErr: true,
		},
		{
			name: "invalid json",
			args: args{
				ctx: context.Background(),
				authTokenPrivateFunc: func(gati *ecr.GetAuthorizationTokenInput) (*ecr.GetAuthorizationTokenOutput, error) {
					return nil, errors.New("boom")
				},
				jsonSpec: &apiextensions.JSON{
					Raw: []byte(``),
				},
			},
			wantErr: true,
		},
		{
			name: "private ECR full spec",
			args: args{
				ctx:       context.Background(),
				namespace: "foobar",
				kube: clientfake.NewClientBuilder().WithObjects(&v1.Secret{
					Name:      "my-aws-creds",
					Namespace: "foobar",
					Data: map[string][]byte{
						"key-id":        []byte("foo"),
						"access-secret": []byte("bar"),
					},
				}).Build(),
				authTokenPrivateFunc: func(in *ecr.GetAuthorizationTokenInput) (*ecr.GetAuthorizationTokenOutput, error) {
					t := time.Unix(1234, 0)
					return &ecr.GetAuthorizationTokenOutput{
						AuthorizationData: []ecrtypes.AuthorizationData{
							{
								AuthorizationToken: new(base64.StdEncoding.EncodeToString([]byte("uuser:pass"))),
								ProxyEndpoint:      new("foo"),
								ExpiresAt:          &t,
							},
						},
					}, nil
				},
				jsonSpec: &apiextensions.JSON{
					Raw: []byte(`apiVersion: generators.external-secrets.io/v1alpha1
kind: ECRAuthorizationToken
spec:
  region: eu-west-1
  role: "my-role"
  scope: private
  auth:
    secretRef:
      accessKeyIDSecretRef:
        name: "my-aws-creds"
        key: "key-id"
      secretAccessKeySecretRef:
        name: "my-aws-creds"
        key: "access-secret"`),
				},
			},
			want: map[string][]byte{
				"username":       []byte("uuser"),
				"password":       []byte("pass"),
				"proxy_endpoint": []byte("foo"),
				"expires_at":     []byte("1234"),
			},
		},
		{
			name: "public ECR full spec",
			args: args{
				ctx:       context.Background(),
				namespace: "foobar",
				authTokenPublicFunc: func(in *ecrpublic.GetAuthorizationTokenInput) (*ecrpublic.GetAuthorizationTokenOutput, error) {
					t := time.Unix(5678, 0)
					return &ecrpublic.GetAuthorizationTokenOutput{
						AuthorizationData: &ecrpublictypes.AuthorizationData{
							AuthorizationToken: new(base64.StdEncoding.EncodeToString([]byte("pubuser:pubpass"))),
							ExpiresAt:          &t,
						},
					}, nil
				},
				jsonSpec: &apiextensions.JSON{
					Raw: []byte(`apiVersion: generators.external-secrets.io/v1alpha1
kind: ECRAuthorizationToken
spec:
  region: us-east-1
  role: "my-role"
  scope: public`),
				},
			},
			want: map[string][]byte{
				"username":   []byte("pubuser"),
				"password":   []byte("pubpass"),
				"expires_at": []byte("5678"),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := &Generator{}
			got, _, err := g.generate(
				tt.args.ctx,
				tt.args.jsonSpec,
				tt.args.kube,
				tt.args.namespace,
				func(cfg *aws.Config) ecrAPI {
					return &FakeECRPrivate{
						authTokenFunc: tt.args.authTokenPrivateFunc,
					}
				},
				func(cfg *aws.Config) ecrPublicAPI {
					return &FakeECRPublic{
						authTokenFunc: tt.args.authTokenPublicFunc,
					}
				},
				func(cfg *aws.Config) signinAPI { return &FakeSignin{} },
			)
			if (err != nil) != tt.wantErr {
				t.Errorf("Generator.Generate() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Generator.Generate() = %v, want %v", got, tt.want)
			}
		})
	}
}

type FakeECRPrivate struct {
	authTokenFunc func(*ecr.GetAuthorizationTokenInput) (*ecr.GetAuthorizationTokenOutput, error)
}

func (e *FakeECRPrivate) GetAuthorizationToken(ctx context.Context, params *ecr.GetAuthorizationTokenInput, optFns ...func(*ecr.Options)) (*ecr.GetAuthorizationTokenOutput, error) {
	return e.authTokenFunc(params)
}

type FakeECRPublic struct {
	authTokenFunc func(*ecrpublic.GetAuthorizationTokenInput) (*ecrpublic.GetAuthorizationTokenOutput, error)
}

func (e *FakeECRPublic) GetAuthorizationToken(ctx context.Context, params *ecrpublic.GetAuthorizationTokenInput, optFns ...func(*ecrpublic.Options)) (*ecrpublic.GetAuthorizationTokenOutput, error) {
	return e.authTokenFunc(params)
}

type FakeSignin struct {
	tokenFunc func(*signin.CreateBearerTokenInput) (*signin.CreateBearerTokenOutput, error)
}

func (f *FakeSignin) CreateBearerToken(ctx context.Context, params *signin.CreateBearerTokenInput, optFns ...func(*signin.Options)) (*signin.CreateBearerTokenOutput, error) {
	return f.tokenFunc(params)
}

const globalSpecHeader = `apiVersion: generators.external-secrets.io/v1alpha1
kind: ECRAuthorizationToken
spec:
  region: eu-west-2
  tokenType: global
`

type signinFunc = func(*signin.CreateBearerTokenInput) (*signin.CreateBearerTokenOutput, error)

// generateGlobal runs the generator with only the Sign-In API faked and returns
// the request that reached it.
func generateGlobal(t *testing.T, spec string, tokenFunc signinFunc) (map[string][]byte, *signin.CreateBearerTokenInput, error) {
	t.Helper()
	// Do not load the AWS configuration of the machine running the tests.
	orig := newSession
	newSession = func(context.Context, esv1.AWSAuth, string, string, client.Client, string) (*aws.Config, error) {
		return &aws.Config{Region: "eu-west-2"}, nil
	}
	t.Cleanup(func() { newSession = orig })
	var gotIn *signin.CreateBearerTokenInput
	fake := &FakeSignin{tokenFunc: func(in *signin.CreateBearerTokenInput) (*signin.CreateBearerTokenOutput, error) {
		gotIn = in
		return tokenFunc(in)
	}}
	got, _, err := (&Generator{}).generate(
		context.Background(),
		&apiextensions.JSON{Raw: []byte(spec)},
		clientfake.NewClientBuilder().Build(),
		"foobar",
		func(*aws.Config) ecrAPI { t.Fatal("regional API must not be called"); return nil },
		func(*aws.Config) ecrPublicAPI { t.Fatal("public API must not be called"); return nil },
		func(*aws.Config) signinAPI { return fake },
	)
	return got, gotIn, err
}

func tokenResponse(expiresIn int32) signinFunc {
	return func(*signin.CreateBearerTokenInput) (*signin.CreateBearerTokenOutput, error) {
		return &signin.CreateBearerTokenOutput{AccessToken: aws.String("tok"), ExpiresIn: aws.Int32(expiresIn)}, nil
	}
}

func TestGenerateGlobal(t *testing.T) {
	tests := []struct {
		name         string
		spec         string
		expiresIn    int32
		wantDuration *int32
	}{
		{name: "default duration is not sent", spec: globalSpecHeader, expiresIn: 43200},
		{name: "custom duration", spec: globalSpecHeader + "  duration: 5m\n", expiresIn: 300, wantDuration: aws.Int32(300)},
		{name: "maximum duration", spec: globalSpecHeader + "  duration: 12h\n", expiresIn: 43200, wantDuration: aws.Int32(43200)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := time.Now()
			got, in, err := generateGlobal(t, tt.spec, tokenResponse(tt.expiresIn))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if aws.ToString(in.GrantType) != "client_credentials" || aws.ToString(in.Resource) != "ecr.amazonaws.com" {
				t.Errorf("unexpected request %+v", in)
			}
			if !reflect.DeepEqual(in.DurationSeconds, tt.wantDuration) {
				t.Errorf("DurationSeconds = %v, want %v", in.DurationSeconds, tt.wantDuration)
			}
			assertGlobalOutput(t, got, before, time.Duration(tt.expiresIn)*time.Second)
		})
	}
}

// The expiry is measured from the start of the request, so a slow response must
// not push expires_at later than ExpiresIn after the request began.
func TestGenerateGlobalExpiryIgnoresResponseDelay(t *testing.T) {
	const delay = 1100 * time.Millisecond
	before := time.Now()
	got, _, err := generateGlobal(t, globalSpecHeader+"  duration: 5m\n", func(*signin.CreateBearerTokenInput) (*signin.CreateBearerTokenOutput, error) {
		time.Sleep(delay)
		return &signin.CreateBearerTokenOutput{AccessToken: aws.String("tok"), ExpiresIn: aws.Int32(300)}, nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	after := time.Now()
	exp, err := strconv.ParseInt(string(got["expires_at"]), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	if want := before.Add(300 * time.Second).Unix(); exp < want {
		t.Errorf("expires_at = %d, want at least %d", exp, want)
	}
	// Measured after the response, the expiry would be >= after+300s, which is
	// at least one whole second past the request-start based value.
	if limit := after.Add(300*time.Second).Unix() - 1; exp > limit {
		t.Errorf("expires_at = %d includes the response delay, want at most %d", exp, limit)
	}
}

func assertGlobalOutput(t *testing.T, got map[string][]byte, before time.Time, wantExpiry time.Duration) {
	t.Helper()
	if string(got["username"]) != "AWS" || string(got["password"]) != "tok" {
		t.Errorf("unexpected credentials: %v", got)
	}
	if _, ok := got["proxy_endpoint"]; ok {
		t.Error("global tokens must not set proxy_endpoint")
	}
	exp, err := strconv.ParseInt(string(got["expires_at"]), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	lo, hi := before.Add(wantExpiry).Unix(), time.Now().Add(wantExpiry).Unix()
	if exp < lo || exp > hi {
		t.Errorf("expires_at = %d, want between %d and %d", exp, lo, hi)
	}
}

func TestGenerateGlobalErrors(t *testing.T) {
	tests := []struct {
		name      string
		spec      string
		tokenFunc signinFunc
		wantErr   string
	}{
		{name: "duration below minimum", spec: globalSpecHeader + "  duration: 4m\n", wantErr: "duration must be between"},
		{name: "duration above maximum", spec: globalSpecHeader + "  duration: 13h\n", wantErr: "duration must be between"},
		{name: "duration with regional token", spec: "spec:\n  region: eu-west-2\n  duration: 1h\n", wantErr: "only supported with tokenType global"},
		{name: "global with public scope", spec: globalSpecHeader + "  scope: public\n", wantErr: "not supported with scope public"},
		{name: "unknown token type", spec: "spec:\n  region: eu-west-2\n  tokenType: weekly\n", wantErr: "unknown tokenType"},
		{
			name: "api error",
			spec: globalSpecHeader,
			tokenFunc: func(*signin.CreateBearerTokenInput) (*signin.CreateBearerTokenOutput, error) {
				return nil, errors.New("boom")
			},
			wantErr: "unable to get global authorization token: boom",
		},
		{
			name: "empty token",
			spec: globalSpecHeader,
			tokenFunc: func(*signin.CreateBearerTokenInput) (*signin.CreateBearerTokenOutput, error) {
				return &signin.CreateBearerTokenOutput{}, nil
			},
			wantErr: "missing access token",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.tokenFunc == nil {
				// validation errors must be reported before any API call.
				tt.tokenFunc = func(*signin.CreateBearerTokenInput) (*signin.CreateBearerTokenOutput, error) {
					t.Error("Sign-In API must not be called")
					return nil, errors.New("unreachable")
				}
			}
			_, _, err := generateGlobal(t, tt.spec, tt.tokenFunc)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}
