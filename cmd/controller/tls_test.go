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
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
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
		{name: "Go's name for an unknown ID", input: []string{"CurveID(9999)"}, wantErr: true},
		{name: "Go's unknown-ID form of a known ID", input: []string{"CurveID(29)"}, wantErr: true},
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
		{name: "HTTP/2 accepts a cipher list without AES_128_GCM", ciphers: "TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384", http2: true},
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

func TestHTTP2TLS12AcceptsAES256(t *testing.T) {
	for _, component := range []string{"metrics", "webhook"} {
		t.Run(component, func(t *testing.T) {
			addr := startHTTP2TLSServer(t, component, "TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384")
			transport := http.DefaultTransport.(*http.Transport).Clone()
			transport.Proxy = nil
			transport.ForceAttemptHTTP2 = true
			transport.TLSClientConfig = &tls.Config{
				InsecureSkipVerify: true,
				MinVersion:         tls.VersionTLS12,
				MaxVersion:         tls.VersionTLS12,
				CipherSuites:       []uint16{tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384},
			}
			t.Cleanup(transport.CloseIdleConnections)
			client := &http.Client{Transport: transport, Timeout: 5 * time.Second}

			resp, err := client.Get("https://" + addr + "/metrics")
			require.NoError(t, err)
			defer resp.Body.Close()
			require.Equal(t, http.StatusOK, resp.StatusCode)
			require.Equal(t, 2, resp.ProtoMajor)
			require.Equal(t, uint16(tls.VersionTLS12), resp.TLS.Version)
			require.Equal(t, tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384, resp.TLS.CipherSuite)
		})
	}
}

func TestHTTP2TLS12RejectsCBC(t *testing.T) {
	for _, component := range []string{"metrics", "webhook"} {
		t.Run(component, func(t *testing.T) {
			addr := startHTTP2TLSServer(t, component, "TLS_ECDHE_RSA_WITH_AES_128_CBC_SHA")
			conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", addr, &tls.Config{
				InsecureSkipVerify: true,
				MinVersion:         tls.VersionTLS12,
				MaxVersion:         tls.VersionTLS12,
				CipherSuites:       []uint16{tls.TLS_ECDHE_RSA_WITH_AES_128_CBC_SHA},
				NextProtos:         []string{"h2"},
			})
			require.NoError(t, err)
			defer conn.Close()
			require.Equal(t, "h2", conn.ConnectionState().NegotiatedProtocol)
			require.NoError(t, conn.SetDeadline(time.Now().Add(5*time.Second)))

			// Read raw frames so a client's own cipher checks cannot mask a missing server-side rejection.
			_, err = io.WriteString(conn, http2.ClientPreface)
			require.NoError(t, err)
			frame, err := http2.NewFramer(conn, conn).ReadFrame()
			require.NoError(t, err)
			goAway, ok := frame.(*http2.GoAwayFrame)
			require.True(t, ok, "expected GOAWAY, got %T", frame)
			require.Equal(t, http2.ErrCodeInadequateSecurity, goAway.ErrCode)
		})
	}
}

// Exercise controller-runtime's listeners: TLSOpts do not configure http.Server.TLSConfig.
func startHTTP2TLSServer(t *testing.T, component, ciphers string) string {
	t.Helper()
	opts, err := buildTLSConfigFuncs(ciphers, "", nil, true)
	require.NoError(t, err)
	certServer := httptest.NewTLSServer(nil)
	cert := certServer.TLS.Certificates[0]
	certServer.Close()
	opts = append(opts, func(cfg *tls.Config) {
		cfg.GetCertificate = func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return &cert, nil }
	})

	var start func(context.Context) error
	var getAddr func() string
	if component == "metrics" {
		srv, err := metricsserver.NewServer(metricsserver.Options{
			BindAddress: "127.0.0.1:0", SecureServing: true, TLSOpts: opts,
		}, nil, nil)
		require.NoError(t, err)
		start = srv.Start
		getAddr = srv.(interface{ GetBindAddr() string }).GetBindAddr
	} else {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		addr := listener.Addr().String()
		port := listener.Addr().(*net.TCPAddr).Port
		require.NoError(t, listener.Close())
		srv := webhook.NewServer(webhook.Options{Host: "127.0.0.1", Port: port, TLSOpts: opts})
		srv.Register("/metrics", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		start = srv.Start
		getAddr = func() string { return addr }
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- start(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Error("TLS server did not stop")
		}
	})
	require.Eventually(t, func() bool {
		addr := getAddr()
		if addr == "" {
			return false
		}
		conn, err := net.DialTimeout("tcp", addr, 50*time.Millisecond)
		if err != nil {
			return false
		}
		conn.Close()
		return true
	}, 5*time.Second, 10*time.Millisecond)
	return getAddr()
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
