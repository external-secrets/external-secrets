//go:build !wasip1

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

package sprig

import (
	"crypto/dsa"
	"crypto/rand"
	"crypto/rsa"

	"golang.org/x/crypto/scrypt"
)

// The three steps below are the ones that WebAssembly makes too slow or too memory-hungry:
// in the sandbox program of the wasm renderer, the file slow_wasip1.go replaces them with
// calls into the controller, and the controller runs these. Their cost does not depend on
// what a template passes: keep it that way when one of them changes.

// GenerateRSAKey generates an RSA key of the given size.
func GenerateRSAKey(bits int) (*rsa.PrivateKey, error) {
	return rsa.GenerateKey(rand.Reader, bits)
}

// GenerateDSAKey generates a DSA key with parameters of 2048 and 256 bits.
func GenerateDSAKey() (*dsa.PrivateKey, error) {
	key := new(dsa.PrivateKey)
	if err := dsa.GenerateParameters(&key.Parameters, rand.Reader, dsa.L2048N256); err != nil {
		return nil, err
	}
	return key, dsa.GenerateKey(key, rand.Reader)
}

// ScryptKey is the scrypt step of derivePassword. It allocates 32 MiB: 128 bytes x N (32768) x r (8).
func ScryptKey(password, salt []byte) ([]byte, error) {
	return scrypt.Key(password, salt, 32768, 8, 2, ScryptKeyBytes)
}
