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

// Package decoding provides helpers for decoding ExternalSecret values.
package decoding

import (
	"encoding/base64"
	"fmt"
)

// The decoding strategies, as the API spells them. This package imports no API package: the
// template engine uses it inside the WebAssembly sandbox, where the Kubernetes packages that
// the API brings would multiply the size of the sandbox program.
const (
	strategyBase64    = "Base64"
	strategyBase64URL = "Base64URL"
	strategyNone      = "None"
	strategyAuto      = "Auto"
)

// DecodeMap decodes values from a secretMap.
func DecodeMap[S ~string](strategy S, in map[string][]byte) (map[string][]byte, error) {
	out := make(map[string][]byte, len(in))
	for k, v := range in {
		val, err := Decode(strategy, v)
		if err != nil {
			return nil, fmt.Errorf("failure decoding key %v: %w", k, err)
		}
		out[k] = val
	}
	return out, nil
}

// Decode decodes the input byte slice according to the provided decoding strategy.
func Decode[S ~string](strategy S, in []byte) ([]byte, error) {
	switch string(strategy) {
	case strategyBase64:
		out, err := base64.StdEncoding.DecodeString(string(in))
		if err != nil {
			return nil, err
		}
		return out, nil
	case strategyBase64URL:
		out, err := base64.URLEncoding.DecodeString(string(in))
		if err != nil {
			return nil, err
		}
		return out, nil
	case strategyNone:
		return in, nil
	// default when stored version is v1alpha1
	case "":
		return in, nil
	case strategyAuto:
		out, err := Decode(strategyBase64, in)
		if err != nil {
			out, err := Decode(strategyBase64URL, in)
			if err != nil {
				return Decode(strategyNone, in)
			}
			return out, nil
		}
		return out, nil
	default:
		return nil, fmt.Errorf("decoding strategy %v is not supported", strategy)
	}
}
