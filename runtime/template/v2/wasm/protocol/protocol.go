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

// Package protocol defines what the wasm renderer and its sandbox program say to each other:
// one request per call of a session, one response per request. Both sides link it, so it
// imports no Kubernetes package.
package protocol

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"

	tpldiag "github.com/external-secrets/external-secrets/runtime/template/diagnostics"
	"github.com/external-secrets/external-secrets/runtime/template/v2/render"
)

// Marker starts every response. Text that a template function prints by accident does not
// start with it, so it cannot pass for a result.
const Marker = "\x00ESO-RESULT\x00"

// The operations of a request, one per method of a session.
const (
	OpFilterKeys     = "FilterKeys"
	OpRewriteKeys    = "RewriteKeys"
	OpMergeSecretMap = "MergeSecretMap"
	OpRenderSecret   = "RenderSecret"
	OpRenderManifest = "RenderManifest"
)

// Request is one call of a session.
type Request struct {
	Op string

	Keys     []string            `json:",omitempty"` // FilterKeys, RewriteKeys
	Regexp   string              `json:",omitempty"` // FilterKeys
	Rewrites []render.KeyRewrite `json:",omitempty"` // RewriteKeys

	SecretMap map[string][]byte   `json:",omitempty"` // MergeSecretMap: the secret map. Renders: the provider data
	Merge     render.MergeRewrite `json:",omitzero"`  // MergeSecretMap
	Templates []render.Template   `json:",omitempty"` // RenderSecret, RenderManifest
}

// Response is the result of one request: values, or an index and a code. It has no field for
// text, so the sandbox program cannot send a message that the controller would print.
//
// No field omits its empty value: a nil map and an empty one stay what the engine returned.
type Response struct {
	Index int
	Code  tpldiag.Code

	Keys        []string          // FilterKeys, RewriteKeys
	SecretMap   map[string][]byte // MergeSecretMap, and the data of RenderSecret
	Labels      map[string]string // RenderSecret
	Annotations map[string]string // RenderSecret
	Values      []json.RawMessage // RenderManifest
}

// ErrFrameTooLarge reports a frame that announces more bytes than its reader accepts.
var ErrFrameTooLarge = errors.New("frame exceeds the limit")

// WriteFrame writes prefix, the length of the JSON of v, and that JSON, in one Write.
func WriteFrame(w io.Writer, prefix string, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	frame := make([]byte, 0, len(prefix)+4+len(body))
	frame = append(frame, prefix...)
	frame = binary.LittleEndian.AppendUint32(frame, uint32(len(body))) //nolint:gosec // a frame is far below 4 GiB: the sandbox memory caps it
	_, err = w.Write(append(frame, body...))
	return err
}

// ReadFrame reads one length and that many bytes of JSON into v. It refuses a length above limit.
func ReadFrame(r io.Reader, limit uint32, v any) error {
	var length uint32
	if err := binary.Read(r, binary.LittleEndian, &length); err != nil {
		return err
	}
	if length > limit {
		return ErrFrameTooLarge
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(r, body); err != nil {
		return err
	}
	return json.Unmarshal(body, v)
}
