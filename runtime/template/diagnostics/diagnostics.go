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

// Package diagnostics defines the closed set of reasons for which templating fails.
// A template can copy a secret into its own error message, so ESO publishes no error text
// that it did not write: a failure is one of these codes, and each code has one constant
// message. Import it as tpldiag.
package diagnostics

// Code is one reason for a templating failure. It is a number so that it cannot carry text:
// a faulty renderer has no field to leak through.
type Code uint8

// The codes. Add one here with its message in messages.
const (
	// Unknown is the zero value, and what a number outside the set reads as.
	Unknown Code = iota

	// Load.
	InvalidTarget
	InvalidScope
	UnsupportedEngine

	// Session.
	Parse
	Execute
	OutputLimit
	Decode
	YAML
	RewriteRegexp
	RewriteMerge
	FilterRegexp

	// Renderer.
	TimeBudget
	MemoryLimit
	Crashed

	// Build.
	Apply
)

var messages = [...]string{
	Unknown:           "templating failed",
	InvalidTarget:     "the kind of target does not accept this template target",
	InvalidScope:      "templateAs must be Values or KeysAndValues",
	UnsupportedEngine: "engineVersion must be v2",
	Parse:             "template parsing failed",
	Execute:           "template execution failed",
	OutputLimit:       "output exceeds the limit of 1 MiB for one output, or 3 MiB for all outputs of one render",
	Decode:            "a rendered value does not decode with valuesDecodingStrategy",
	YAML:              "the rendered output is not the YAML that its target needs",
	RewriteRegexp:     "regexp rewrite failed",
	RewriteMerge:      "merge rewrite failed",
	FilterRegexp:      "key filter failed",
	TimeBudget:        "evaluation exceeded its time budget (--template-render-timeout)",
	MemoryLimit:       "evaluation exceeded its memory limit (--template-render-memory)",
	Crashed:           "the template renderer stopped",
	Apply:             "the target cannot hold a rendered value",
}

// Message returns the constant message of the code.
func (c Code) Message() string {
	if int(c) >= len(messages) {
		return messages[Unknown]
	}
	return messages[c]
}
