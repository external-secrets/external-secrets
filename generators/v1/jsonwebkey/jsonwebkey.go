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

// Package jsonwebkey provides functionality for generating asymmetric key pairs as JSON Web Keys.
package jsonwebkey

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"unicode/utf8"

	"github.com/lestrrat-go/jwx/v2/jwa"
	"github.com/lestrrat-go/jwx/v2/jwk"
	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	genv1alpha1 "github.com/external-secrets/external-secrets/apis/generators/v1alpha1"
)

// Generator implements generating asymmetric key pairs as JSON Web Keys functionality.
type Generator struct{}

const (
	defaultAlg        = jwa.ES256
	defaultRSAKeySize = 3072
	maxKidLength      = 100

	errNoSpec            = "no config spec provided"
	errParseSpec         = "unable to parse spec: %w"
	errUnsupportedAlg    = "unsupported alg %q, must be one of ES256, ES384, ES512, RS256, RS384, RS512, PS256, PS384, PS512, EdDSA"
	errKeySizeNotAllowed = "keySize is only allowed for the RSA algorithms RS256, RS384, RS512, PS256, PS384 and PS512, not for %s"
	errUnsupportedSize   = "unsupported keySize %d, must be 2048, 3072 or 4096"
	errUnsupportedUse    = "unsupported use %q, must be sig"
	errKidTooLong        = "kid is longer than %d characters"
	errGenerateKey       = "unable to generate key: %w"
	errEncodeJWK         = "unable to encode JWK: %w"
)

var (
	rsaAlgs       = []jwa.SignatureAlgorithm{jwa.RS256, jwa.RS384, jwa.RS512, jwa.PS256, jwa.PS384, jwa.PS512}
	supportedAlgs = slices.Concat(rsaAlgs, []jwa.SignatureAlgorithm{jwa.ES256, jwa.ES384, jwa.ES512, jwa.EdDSA})
	rsaKeySizes   = []int{2048, 3072, 4096}
)

// keyConfig is the validated spec with defaults applied.
type keyConfig struct {
	alg     jwa.SignatureAlgorithm
	keySize int // RSA only
	kid     string
}

// Generate creates a new key pair and returns it as private JWK, public JWK and key ID.
func (g *Generator) Generate(_ context.Context, jsonSpec *apiextensions.JSON, _ client.Client, _ string) (map[string][]byte, genv1alpha1.GeneratorProviderState, error) {
	cfg, err := parseSpec(jsonSpec)
	if err != nil {
		return nil, nil, err
	}

	signer, err := newSigner(cfg.alg, cfg.keySize)
	if err != nil {
		return nil, nil, fmt.Errorf(errGenerateKey, err)
	}

	privateJWK, publicJWK, kid, err := toJWKs(signer, cfg.alg, cfg.kid)
	if err != nil {
		return nil, nil, fmt.Errorf(errEncodeJWK, err)
	}

	return map[string][]byte{
		"jwk":       privateJWK,
		"publicJwk": publicJWK,
		"kid":       []byte(kid),
	}, nil, nil
}

// Cleanup does nothing, the generator is stateless.
func (g *Generator) Cleanup(_ context.Context, _ *apiextensions.JSON, _ genv1alpha1.GeneratorProviderState, _ client.Client, _ string) error {
	return nil
}

// parseSpec reads the spec, applies the defaults and validates it.
func parseSpec(jsonSpec *apiextensions.JSON) (keyConfig, error) {
	if jsonSpec == nil {
		return keyConfig{}, errors.New(errNoSpec)
	}
	var res genv1alpha1.JSONWebKey
	if err := yaml.Unmarshal(jsonSpec.Raw, &res); err != nil {
		return keyConfig{}, fmt.Errorf(errParseSpec, err)
	}
	spec := res.Spec

	cfg := keyConfig{alg: defaultAlg, keySize: defaultRSAKeySize, kid: spec.Kid}
	if spec.Alg != "" {
		cfg.alg = jwa.SignatureAlgorithm(spec.Alg)
	}
	if !slices.Contains(supportedAlgs, cfg.alg) {
		return keyConfig{}, fmt.Errorf(errUnsupportedAlg, cfg.alg)
	}
	if spec.KeySize != nil {
		if !slices.Contains(rsaAlgs, cfg.alg) {
			return keyConfig{}, fmt.Errorf(errKeySizeNotAllowed, cfg.alg)
		}
		if !slices.Contains(rsaKeySizes, *spec.KeySize) {
			return keyConfig{}, fmt.Errorf(errUnsupportedSize, *spec.KeySize)
		}
		cfg.keySize = *spec.KeySize
	}
	if utf8.RuneCountInString(spec.Kid) > maxKidLength {
		return keyConfig{}, fmt.Errorf(errKidTooLong, maxKidLength)
	}
	if spec.Use != "" && spec.Use != jwk.ForSignature.String() {
		return keyConfig{}, fmt.Errorf(errUnsupportedUse, spec.Use)
	}
	return cfg, nil
}

// newSigner creates a private key that matches alg. keySize is only used for RSA.
func newSigner(alg jwa.SignatureAlgorithm, keySize int) (crypto.Signer, error) {
	//nolint:exhaustive // parseSpec only lets the supported algorithms through.
	switch alg {
	case jwa.RS256, jwa.RS384, jwa.RS512, jwa.PS256, jwa.PS384, jwa.PS512:
		return rsa.GenerateKey(rand.Reader, keySize)
	case jwa.ES256:
		return ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case jwa.ES384:
		return ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	case jwa.ES512:
		return ecdsa.GenerateKey(elliptic.P521(), rand.Reader)
	case jwa.EdDSA:
		_, key, err := ed25519.GenerateKey(rand.Reader)
		return key, err
	default:
		return nil, fmt.Errorf(errUnsupportedAlg, alg)
	}
}

// toJWKs encodes the key as private and public JWK. An empty kid defaults to the key thumbprint.
func toJWKs(signer crypto.Signer, alg jwa.SignatureAlgorithm, kid string) (privateJWK, publicJWK []byte, keyID string, err error) {
	key, err := jwk.FromRaw(signer)
	if err != nil {
		return nil, nil, "", err
	}

	if kid == "" {
		if kid, err = thumbprintKid(key); err != nil {
			return nil, nil, "", err
		}
	}

	if err := key.Set(jwk.KeyIDKey, kid); err != nil {
		return nil, nil, "", err
	}
	if err := key.Set(jwk.AlgorithmKey, alg); err != nil {
		return nil, nil, "", err
	}
	if err := key.Set(jwk.KeyUsageKey, jwk.ForSignature); err != nil {
		return nil, nil, "", err
	}

	publicKey, err := key.PublicKey()
	if err != nil {
		return nil, nil, "", err
	}
	publicJWK, err = json.Marshal(publicKey)
	if err != nil {
		return nil, nil, "", err
	}

	privateJWK, err = json.Marshal(key)
	if err != nil {
		return nil, nil, "", err
	}

	return privateJWK, publicJWK, kid, nil
}

// thumbprintKid returns the full RFC 7638 SHA-256 thumbprint as kid. The hash is binary and the kid must be
// a readable string, so it is base64url encoded without padding, the same way other JWT libraries do it.
func thumbprintKid(key jwk.Key) (string, error) {
	thumbprint, err := key.Thumbprint(crypto.SHA256)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(thumbprint), nil
}

// NewGenerator creates a new Generator instance.
func NewGenerator() genv1alpha1.Generator {
	return &Generator{}
}

// Kind returns the generator kind.
func Kind() string {
	return string(genv1alpha1.GeneratorKindJSONWebKey)
}
