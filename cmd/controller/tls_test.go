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

package controller

import (
	"crypto/tls"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseCurvePreferences(t *testing.T) {
	tests := []struct {
		name    string
		input   []string
		want    []tls.CurveID
		wantErr bool
	}{
		{name: "nil uses defaults"},
		{name: "empty uses defaults", input: []string{}},
		{name: "blank entries use defaults", input: []string{"", " "}},
		{name: "whitespace and blanks", input: []string{" X25519 ", "", "CurveP256"}, want: []tls.CurveID{tls.X25519, tls.CurveP256}},
		{
			name:  "standard names",
			input: []string{"X25519", "CurveP256", "CurveP384", "CurveP521"},
			want:  []tls.CurveID{tls.X25519, tls.CurveP256, tls.CurveP384, tls.CurveP521},
		},
		{
			name:  "legacy aliases",
			input: []string{"P-256", "P256", "P-384", "P384", "P-521", "P521"},
			want:  []tls.CurveID{tls.CurveP256, tls.CurveP256, tls.CurveP384, tls.CurveP384, tls.CurveP521, tls.CurveP521},
		},
		{name: "decimal ID", input: []string{"29"}, want: []tls.CurveID{tls.X25519}},
		{name: "zero-padded ID", input: []string{"029"}, want: []tls.CurveID{tls.X25519}},
		{name: "hybrid decimal ID", input: []string{"4588"}, want: []tls.CurveID{tls.X25519MLKEM768}},
		{name: "X25519MLKEM768", input: []string{"X25519MLKEM768"}, want: []tls.CurveID{tls.X25519MLKEM768}},
		{name: "SecP256r1MLKEM768", input: []string{"SecP256r1MLKEM768"}, want: []tls.CurveID{tls.SecP256r1MLKEM768}},
		{name: "SecP384r1MLKEM1024", input: []string{"SecP384r1MLKEM1024"}, want: []tls.CurveID{tls.SecP384r1MLKEM1024}},
		{name: "MLKEM1024", input: []string{"MLKEM1024"}, want: []tls.CurveID{tls.MLKEM1024}},
		{name: "MLKEM1024 decimal ID", input: []string{"514"}, want: []tls.CurveID{tls.MLKEM1024}},
		{name: "unknown name", input: []string{"not-a-curve"}, wantErr: true},
		{name: "unknown ID", input: []string{"9999"}, wantErr: true},
		{name: "zero ID", input: []string{"0"}, wantErr: true},
		{name: "overflowing ID", input: []string{"65565"}, wantErr: true},
		{name: "negative ID", input: []string{"-29"}, wantErr: true},
		{name: "hexadecimal ID", input: []string{"0x1d"}, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseCurvePreferences(tt.input)
			if tt.wantErr {
				require.Error(t, err)
				require.Nil(t, got)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestParseCipherSuites(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    []uint16
		wantErr bool
	}{
		{name: "empty uses defaults"},
		{
			name:  "single suite",
			input: "TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256",
			want:  []uint16{tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256},
		},
		{
			name:  "multiple suites",
			input: "TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256",
			want:  []uint16{tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256, tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256},
		},
		{name: "unknown suite", input: "NOT_A_REAL_CIPHER", wantErr: true},
		{name: "empty entry", input: "TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseCipherSuites(tt.input)
			if tt.wantErr {
				require.Error(t, err)
				require.Nil(t, got)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestParseCipherSuitesRejectsInsecure(t *testing.T) {
	for _, suite := range tls.InsecureCipherSuites() {
		t.Run(suite.Name, func(t *testing.T) {
			ids, err := parseCipherSuites("TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256," + suite.Name)
			require.Error(t, err)
			require.Nil(t, ids)

			opts, err := buildTLSConfigFuncs(suite.Name, "1.3", nil, true)
			require.Error(t, err)
			require.Nil(t, opts)
		})
	}
}

func TestBuildTLSConfigFuncs(t *testing.T) {
	tests := []struct {
		name    string
		ciphers string
		minVer  string
		curves  []string
		http2   bool
		wantErr string
	}{
		{name: "Go defaults"},
		{name: "HTTP/2 with Go defaults", http2: true},
		{name: "invalid cipher", ciphers: "NOT_A_REAL_CIPHER", wantErr: "unable to parse tls ciphers"},
		{name: "invalid version", minVer: "1.4", wantErr: "unable to parse tls min version"},
		{name: "invalid curve", curves: []string{"not-a-curve"}, wantErr: "unable to parse tls curve preferences"},
		{name: "RSA MTI cipher", ciphers: "TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256", http2: true},
		{name: "ECDSA MTI cipher", ciphers: "TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256", http2: true},
		{
			name: "missing MTI cipher with default version", ciphers: "TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384",
			http2: true, wantErr: "http2:",
		},
		{
			name: "missing MTI cipher with TLS 1.2", ciphers: "TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384",
			minVer: "1.2", http2: true, wantErr: "http2:",
		},
		{
			name: "TLS 1.3 does not require MTI cipher", ciphers: "TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384",
			minVer: "1.3", http2: true,
		},
		{name: "HTTP/1.1 does not require MTI cipher", ciphers: "TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts, err := buildTLSConfigFuncs(tt.ciphers, tt.minVer, tt.curves, tt.http2)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				require.Nil(t, opts)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestBuildTLSConfigFuncsPreservesExistingConfig(t *testing.T) {
	for _, tt := range []struct {
		name  string
		http2 bool
	}{
		{name: "HTTP/2 disabled"},
		{name: "HTTP/2 enabled", http2: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			opts, err := buildTLSConfigFuncs("", "", []string{" ", ""}, tt.http2)
			require.NoError(t, err)

			cfg := &tls.Config{
				MinVersion:       tls.VersionTLS13,
				CipherSuites:     []uint16{tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384},
				CurvePreferences: []tls.CurveID{tls.CurveP384},
				NextProtos:       []string{"h2", "http/1.1"},
				ServerName:       "example.com",
			}
			want := cfg.Clone()
			if !tt.http2 {
				want.NextProtos = []string{"http/1.1"}
			}
			for _, opt := range opts {
				opt(cfg)
			}
			require.Equal(t, want, cfg)
		})
	}
}

func TestBuildTLSConfigFuncsAppliesParsedValues(t *testing.T) {
	opts, err := buildTLSConfigFuncs(
		"TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256",
		"1.2", []string{" X25519 ", "", "029", "P384"}, true,
	)
	require.NoError(t, err)

	cfg := &tls.Config{
		MinVersion:       tls.VersionTLS13,
		CipherSuites:     []uint16{tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384},
		CurvePreferences: []tls.CurveID{tls.CurveP521},
		NextProtos:       []string{"h2", "http/1.1"},
		ServerName:       "example.com",
	}
	for _, opt := range opts {
		opt(cfg)
	}
	require.Equal(t, uint16(tls.VersionTLS12), cfg.MinVersion)
	require.Equal(t, []uint16{
		tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
		tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
	}, cfg.CipherSuites)
	require.Equal(t, []tls.CurveID{tls.X25519, tls.X25519, tls.CurveP384}, cfg.CurvePreferences)
	require.Equal(t, []string{"h2", "http/1.1"}, cfg.NextProtos)
	require.Equal(t, "example.com", cfg.ServerName)
}

func TestParseTLSVersion(t *testing.T) {
	tests := []struct {
		input   string
		want    uint16
		wantErr bool
	}{
		{input: "", want: 0},
		{input: "1.0", wantErr: true},
		{input: "1.1", wantErr: true},
		{input: "1.2", want: tls.VersionTLS12},
		{input: "1.3", want: tls.VersionTLS13},
		{input: "1.4", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got, err := parseTLSVersion(tt.input)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}
