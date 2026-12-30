//go:build wasip1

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
	"crypto/rsa"
	"crypto/x509"
	"encoding/asn1"
	"errors"
	"unsafe"
)

// The controller exports these functions to the sandbox program. Each writes its result at
// out and returns its length, or 0 when it refuses or when the result exceeds size.

//go:wasmimport eso rsa_key
func hostRSAKey(bits uint32, out unsafe.Pointer, size uint32) uint32

//go:wasmimport eso dsa_key
func hostDSAKey(out unsafe.Pointer, size uint32) uint32

//go:wasmimport eso scrypt_key
func hostScryptKey(password unsafe.Pointer, passwordLen uint32, salt unsafe.Pointer, saltLen uint32, out unsafe.Pointer, size uint32) uint32

var errHost = errors.New("the controller refused the call")

// GenerateRSAKey asks the controller for an RSA key, as PKCS #1 DER.
func GenerateRSAKey(bits int) (*rsa.PrivateKey, error) {
	out := make([]byte, HostResultBytes)
	n := hostRSAKey(uint32(bits), unsafe.Pointer(&out[0]), uint32(len(out)))
	if n == 0 {
		return nil, errHost
	}
	return x509.ParsePKCS1PrivateKey(out[:n])
}

// GenerateDSAKey asks the controller for a DSA key, in the ASN.1 form of DSAKeyFormat.
func GenerateDSAKey() (*dsa.PrivateKey, error) {
	out := make([]byte, HostResultBytes)
	n := hostDSAKey(unsafe.Pointer(&out[0]), uint32(len(out)))
	if n == 0 {
		return nil, errHost
	}
	var decoded DSAKeyFormat
	if _, err := asn1.Unmarshal(out[:n], &decoded); err != nil {
		return nil, err
	}
	key := new(dsa.PrivateKey)
	key.P, key.Q, key.G, key.Y, key.X = decoded.P, decoded.Q, decoded.G, decoded.Y, decoded.X
	return key, nil
}

// ScryptKey asks the controller for the scrypt step of derivePassword.
func ScryptKey(password, salt []byte) ([]byte, error) {
	out := make([]byte, ScryptKeyBytes)
	n := hostScryptKey(
		unsafe.Pointer(unsafe.SliceData(password)), uint32(len(password)),
		unsafe.Pointer(unsafe.SliceData(salt)), uint32(len(salt)),
		unsafe.Pointer(&out[0]), uint32(len(out)),
	)
	if n != ScryptKeyBytes {
		return nil, errHost
	}
	return out, nil
}
