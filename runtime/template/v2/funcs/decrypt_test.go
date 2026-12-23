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

package funcs

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"testing"
	"text/template"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func generateRSAPrivateKeyPEM(t testing.TB) (string, *rsa.PrivateKey) {
	t.Helper()
	// Generate a new RSA private key
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err, "failed to generate RSA key")
	privBytes := x509.MarshalPKCS1PrivateKey(priv)
	privPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: privBytes})
	return string(privPEM), priv
}

func TestRsaDecrypt_NoneScheme(t *testing.T) {
	input := "plaintext"
	privateKey := "irrelevant"
	out, err := rsaDecrypt("None", "SHA256", input, privateKey)
	assert.NoError(t, err)
	assert.Equal(t, input, out)
}

func TestRsaDecrypt_InvalidPEM(t *testing.T) {
	_, err := rsaDecrypt("RSA-OAEP", "SHA256", "data", "not-a-valid-pem")
	assert.Error(t, err)
	assert.Equal(t, errDecodePEM, err.Error())
}

func TestRsaDecrypt_InvalidPrivateKey(t *testing.T) {
	// Use a valid PEM block but not a private key
	pemBlock := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("invalid")})
	_, err := rsaDecrypt("RSA-OAEP", "SHA256", "data", string(pemBlock))
	assert.Error(t, err)
	assert.ErrorIs(t, err, errParsePK)
}

func TestRsaDecrypt_UnsupportedScheme(t *testing.T) {
	privateKey, _ := generateRSAPrivateKeyPEM(t)
	_, err := rsaDecrypt("Unsupported", "SHA256", "data", privateKey)
	assert.Error(t, err)
	assert.Equal(t, errors.New(errSchemeNotSupported), err)
}

func TestRsaDecrypt_RSAOAEP_Success(t *testing.T) {
	privateKeyPEM, priv := generateRSAPrivateKeyPEM(t)
	plaintext := []byte("secret-data")
	ciphertext, err := rsa.EncryptOAEP(getHash("SHA256"), rand.Reader, &priv.PublicKey, plaintext, nil)
	assert.NoError(t, err)
	out, err := rsaDecrypt("RSA-OAEP", "SHA256", string(ciphertext), privateKeyPEM)
	assert.NoError(t, err)
	assert.Equal(t, string(plaintext), out)
}

func TestRsaDecrypt_RSAOAEP_DecryptionError(t *testing.T) {
	privateKeyPEM, _ := generateRSAPrivateKeyPEM(t)
	// Pass random data as ciphertext
	_, err := rsaDecrypt("RSA-OAEP", "SHA256", "not-encrypted-data", privateKeyPEM)
	assert.Error(t, err)
	assert.ErrorIs(t, err, errRSADecrypt)
}

func TestDecryptAES(t *testing.T) {
	for _, tc := range []struct {
		name, input, want, errorText string
	}{
		{"round trip", `{{ "hunter2" | encryptAES "password" | decryptAES "password" }}`, "hunter2", ""},
		// Other tools write these paddings. They decrypted before the input was validated and must keep doing so.
		{"zero padding", `{{ "AAAAAAAAAAAAAAAAAAAAAGad08hH9JxX8CNdiUOP9uM=" | decryptAES "password" | trimAll "\x00" }}`, "hunter2", ""},
		{"padding to 32 bytes", `{{ "AAAAAAAAAAAAAAAAAAAAAOF3siCt0y71SnIgmYdEvpXH5dleUgGw6N93YVrTPg1j" | decryptAES "password" }}`, "hunter2", ""},
		// Each of these used to panic.
		{"shorter than the IV", `{{ "AAAA" | decryptAES "password" }}`, "", "invalid ciphertext"},
		{"IV without data", `{{ "AAAAAAAAAAAAAAAAAAAAAA==" | decryptAES "password" }}`, "", "invalid ciphertext"},
		{"partial block", `{{ "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA" | decryptAES "password" }}`, "", "invalid ciphertext"},
		{"padding longer than the data", `{{ "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAP8=" | decryptAES "password" }}`, "", "invalid ciphertext"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmpl, err := template.New("key").Funcs(tplFuncs).Parse(tc.input)
			require.NoError(t, err)
			out, err := ExecuteTemplate(tmpl, nil)
			if tc.errorText != "" {
				require.ErrorContains(t, err, tc.errorText)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, string(out))
		})
	}
}
