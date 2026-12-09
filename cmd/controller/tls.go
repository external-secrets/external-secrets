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
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// parseCipherSuites converts a comma separated list of TLS cipher suite names
// to their IDs. Returns (nil, nil) for an empty string so tls.Config uses Go
// defaults.
func parseCipherSuites(cipherListString string) ([]uint16, error) {
	if cipherListString == "" {
		return nil, nil
	}
	cipherList := strings.Split(cipherListString, ",")
	suites := tls.CipherSuites()
	ret := make([]uint16, 0, len(cipherList))
	for _, name := range cipherList {
		i := slices.IndexFunc(suites, func(suite *tls.CipherSuite) bool { return suite.Name == name })
		if i < 0 {
			return nil, fmt.Errorf("unknown or insecure TLS cipher suite %q", name)
		}
		ret = append(ret, suites[i].ID)
	}
	return ret, nil
}

// parseTLSVersion accepts TLS 1.2 or newer. An empty string leaves Go defaults unchanged.
func parseTLSVersion(version string) (uint16, error) {
	switch version {
	case "":
		return 0, nil
	case "1.2":
		return tls.VersionTLS12, nil
	case "1.3":
		return tls.VersionTLS13, nil
	default:
		return 0, fmt.Errorf("unsupported TLS minimum version %q; valid values are 1.2, 1.3", version)
	}
}

// parseCurvePreferences accepts Go curve names, legacy aliases, and decimal IDs.
// Blank entries are ignored; an empty result leaves Go defaults unchanged.
func parseCurvePreferences(names []string) ([]tls.CurveID, error) {
	var out []tls.CurveID
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		id, err := parseCurveID(name)
		if err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, nil
}

func parseCurveID(name string) (tls.CurveID, error) {
	switch name {
	case "P-256", "P256":
		return tls.CurveP256, nil
	case "P-384", "P384":
		return tls.CurveP384, nil
	case "P-521", "P521":
		return tls.CurveP521, nil
	}
	id, err := strconv.ParseUint(name, 10, 16)
	for _, curve := range []tls.CurveID{
		tls.CurveP256, tls.CurveP384, tls.CurveP521, tls.X25519,
		tls.X25519MLKEM768, tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024, tls.MLKEM1024,
	} {
		if name == curve.String() || (err == nil && id == uint64(curve)) {
			return curve, nil
		}
	}
	return 0, fmt.Errorf("unknown TLS curve preference %q; use a Go curve name or a supported decimal CurveID", name)
}

// buildTLSConfigFuncs validates flags once and returns TLS configuration callbacks.
func buildTLSConfigFuncs(ciphers, minVer string, curves []string, http2 bool) ([]func(*tls.Config), error) {
	cipherIDs, err := parseCipherSuites(ciphers)
	if err != nil {
		return nil, fmt.Errorf("unable to parse tls ciphers: %w", err)
	}
	minVersion, err := parseTLSVersion(minVer)
	if err != nil {
		return nil, fmt.Errorf("unable to parse tls min version: %w", err)
	}
	curveIDs, err := parseCurvePreferences(curves)
	if err != nil {
		return nil, fmt.Errorf("unable to parse tls curve preferences: %w", err)
	}

	// controller-runtime puts TLS on its listener, so net/http cannot validate these cipher suites.
	if http2 && minVersion < tls.VersionTLS13 && len(cipherIDs) > 0 &&
		!slices.Contains(cipherIDs, tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256) &&
		!slices.Contains(cipherIDs, tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256) {
		return nil, fmt.Errorf("http2: --tls-ciphers must include TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256 " +
			"or TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256, or set --tls-min-version=1.3")
	}

	var opts []func(*tls.Config)
	if cipherIDs != nil {
		opts = append(opts, func(cfg *tls.Config) { cfg.CipherSuites = cipherIDs })
	}
	if minVersion != 0 {
		opts = append(opts, func(cfg *tls.Config) { cfg.MinVersion = minVersion })
	}
	if curveIDs != nil {
		opts = append(opts, func(cfg *tls.Config) { cfg.CurvePreferences = curveIDs })
	}
	if !http2 {
		opts = append(opts, func(cfg *tls.Config) { cfg.NextProtos = []string{"http/1.1"} })
	}
	return opts, nil
}
