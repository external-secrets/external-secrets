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
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"os"
	"reflect"
	"testing"

	"github.com/google/go-cmp/cmp"
	gopkcs12 "software.sslmate.com/src/go-pkcs12"
)

func TestPemToPkcs12(t *testing.T) {
	// Mock the random generator, to guarantee to always generate the same output
	gopkcs12.Modern = gopkcs12.Modern.WithRand(MockRandomReader{})

	out, err := pemToPkcs12Pass(certData, keyData, "password")
	if err != nil {
		t.Errorf("pemToPkcs12Pass() got error '%v', expected none", err)
		return
	}

	key, cert, cas, err := decodePFX(out)
	if err != nil || cert == nil || len(cas) != 0 || key == nil {
		t.Fatalf("decoded PFX: key=%v cert=%v cas=%d err=%v", key != nil, cert != nil, len(cas), err)
	}
	assertCertificate(t, cert, certData)
	assertKey(t, key, keyData)
}

func TestFullPemToPkcs12(t *testing.T) {
	// Mock the random generator, to guarantee to always generate the same output
	gopkcs12.Modern = gopkcs12.Modern.WithRand(MockRandomReader{})

	out, err := fullPemToPkcs12Pass(certData+"\n"+otherCert, keyData, "password")
	if err != nil {
		t.Errorf("pemToPkcs12Pass() got error '%v', expected none", err)
		return
	}

	key, cert, cas, err := decodePFX(out)
	if err != nil || cert == nil || len(cas) != 1 || key == nil {
		t.Fatalf("decoded PFX: key=%v cert=%v cas=%d err=%v", key != nil, cert != nil, len(cas), err)
	}
	assertCertificate(t, cert, certData)
	assertCertificate(t, cas[0], otherCert)
	assertKey(t, key, keyData)
}

func TestPemTruststoreToPKCS12(t *testing.T) {
	// Mock the random generator, to guarantee to always generate the same output
	gopkcs12.Modern = gopkcs12.Modern.WithRand(MockRandomReader{})

	out, err := pemTruststoreToPKCS12Pass(certData+"\n"+otherCert, "password")
	if err != nil {
		t.Errorf("pemTruststoreToPKCS12Pass() got error '%v', expected none", err)
		return
	}

	data, err := base64.StdEncoding.DecodeString(out)
	if err != nil {
		t.Fatal(err)
	}
	certs, err := gopkcs12.DecodeTrustStore(data, "password")
	if err != nil || len(certs) != 2 {
		t.Fatalf("decoded truststore: certs=%d err=%v", len(certs), err)
	}
	assertCertificate(t, certs[0], certData)
	assertCertificate(t, certs[1], otherCert)
}

// Compare decoded contents rather than serialized bytes: go-pkcs12 v0.7.4
// adds the RFC 8018-required NULL PRF parameter, changing the PFX encoding.
func decodePFX(encoded string) (any, *x509.Certificate, []*x509.Certificate, error) {
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, nil, nil, err
	}
	return gopkcs12.DecodeChain(data, "password")
}

func assertCertificate(t *testing.T, got *x509.Certificate, encoded string) {
	t.Helper()
	block, _ := pem.Decode([]byte(encoded))
	if block == nil || !reflect.DeepEqual(got.Raw, block.Bytes) {
		t.Fatal("certificate does not match input")
	}
}

func assertKey(t *testing.T, got any, encoded string) {
	t.Helper()
	block, _ := pem.Decode([]byte(encoded))
	if block == nil {
		t.Fatal("invalid input key")
	}
	original, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		original, err = x509.ParsePKCS1PrivateKey(block.Bytes)
	}
	if err != nil || !reflect.DeepEqual(got, original) {
		t.Fatalf("private key does not match input: %v", err)
	}
}

type MockRandomReader struct{}

func (r MockRandomReader) Read(p []byte) (int, error) {
	copy(p, `"0123456789"`)
	return len(p), nil
}

func TestPkcs12certPass(t *testing.T) {
	const (
		leafCertPath         = "_testdata/foo.crt"
		intermediateCertPath = "_testdata/intermediate-ca.crt"
		rootCertPath         = "_testdata/root-ca.crt"
		disjunctCertPath     = "_testdata/disjunct-root-ca.crt"
	)
	type args struct {
		pass     string
		filename string
	}
	type testCase struct {
		name    string
		args    args
		want    []string
		wantErr bool
	}
	tests := []testCase{
		{
			// this case expects the whole chain to be stored
			// in a single bag.
			// bag(1): leaf/root/intermediate cert
			// bag(2): private key
			name: "read file without password",
			args: args{
				pass:     "",
				filename: "_testdata/foo-nopass.pfx",
			},
			want: []string{
				// this order is important
				leafCertPath,
				intermediateCertPath,
				rootCertPath,
			},
		},
		{
			// same as above but with password
			name: "read file with password",
			args: args{
				pass:     "1234",
				filename: "_testdata/foo-withpass-1234.pfx",
			},
			want: []string{
				// this order is important
				leafCertPath,
				intermediateCertPath,
				rootCertPath,
			},
		},
		{
			// cert chain may be stored in different bags
			// this test case uses a pfx that has the following structure:
			// bag(1): leaf certificate
			// bag(2): root + intermediate cert
			// bag(3): private key
			name: "read multibag cert chain",
			args: args{
				pass:     "",
				filename: "_testdata/foo-multibag-nopass.pfx",
			},
			want: []string{
				// this order is important
				leafCertPath,
				intermediateCertPath,
				rootCertPath,
			},
		},
		{
			// cert chain may contain a disjunct cert
			// bag(1): leaf/root/intermediate/disjunct
			// bag(2): private key
			name: "read disjunct cert chain",
			args: args{
				pass:     "",
				filename: "_testdata/foo-disjunct-nopass.pfx",
			},
			want: []string{
				// this order is important
				leafCertPath,
				rootCertPath,
				intermediateCertPath,
				disjunctCertPath,
			},
		},
		{
			name: "read file wrong password",
			args: args{
				pass:     "wrongpass",
				filename: "_testdata/foo-withpass-1234.pfx",
			},
			wantErr: true,
		},
	}

	testFunc := func(t *testing.T, tc testCase) {
		archive, err := os.ReadFile(tc.args.filename)
		if err != nil {
			t.Error(err)
		}
		var expOut []byte
		for _, w := range tc.want {
			c, err := os.ReadFile(w)
			if err != nil {
				t.Error(err)
			}
			expOut = append(expOut, c...)
		}
		got, err := pkcs12certPass(tc.args.pass, string(archive))
		if (err != nil) != tc.wantErr {
			t.Errorf("pkcs12certPass() error = %v, wantErr %v", err, tc.wantErr)
			return
		}
		if diff := cmp.Diff(string(expOut), got); diff != "" {
			t.Errorf("pkcs12certPass() = diff:\n%s", diff)
		}
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testFunc(t, tt)
		})
	}
}
