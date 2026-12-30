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

// Command guest is the sandbox program of the wasm renderer: the template engine, compiled to
// WebAssembly. It serves the calls of one session in a loop, one request and one response at a
// time, until the renderer closes its standard input or destroys the sandbox.
//
// It has no network and no file system. It must import no Kubernetes package: one would
// multiply its size and the memory it needs to start.
package main

import (
	"bufio"
	"context"
	"errors"
	"math"
	"os"
	"time"

	tpldiag "github.com/external-secrets/external-secrets/runtime/template/diagnostics"
	"github.com/external-secrets/external-secrets/runtime/template/v2/funcs"
	"github.com/external-secrets/external-secrets/runtime/template/v2/render"
	"github.com/external-secrets/external-secrets/runtime/template/v2/wasm/protocol"

	_ "time/tzdata" // the sandbox has no file system to read the time zones from
)

func main() {
	var engine funcs.Engine
	if len(os.Args) == 3 {
		engine.LeftDelim, engine.RightDelim = os.Args[1], os.Args[2]
	}

	// Go reads no TZ variable on this platform, so apply the one the renderer passed.
	if zone, err := time.LoadLocation(os.Getenv("TZ")); err == nil && os.Getenv("TZ") != "" {
		time.Local = zone
	}

	in := bufio.NewReader(os.Stdin)
	for {
		var request protocol.Request
		// The sandbox memory bounds a request, so this side sets no limit of its own.
		if err := protocol.ReadFrame(in, math.MaxUint32, &request); err != nil {
			return
		}
		if err := protocol.WriteFrame(os.Stdout, protocol.Marker, serve(engine, &request)); err != nil {
			return
		}
	}
}

// serve runs one request. The renderer enforces the deadline from outside, so the engine gets
// a context that never ends.
func serve(engine funcs.Engine, request *protocol.Request) protocol.Response {
	ctx := context.Background()
	var response protocol.Response
	var err error
	switch request.Op {
	case protocol.OpFilterKeys:
		response.Keys, err = engine.FilterKeys(request.Keys, request.Regexp)
	case protocol.OpRewriteKeys:
		response.Keys, err = engine.RewriteKeys(request.Keys, request.Rewrites)
	case protocol.OpMergeSecretMap:
		response.SecretMap, err = engine.MergeSecretMap(request.SecretMap, request.Merge)
	case protocol.OpRenderSecret:
		response.SecretMap, response.Labels, response.Annotations, err = engine.RenderSecret(ctx, request.SecretMap, request.Templates)
	case protocol.OpRenderManifest:
		response.Values, err = engine.RenderManifest(ctx, request.SecretMap, request.Templates)
	default:
		return protocol.Response{Index: render.NoIndex, Code: tpldiag.Crashed}
	}

	var failed *render.TemplateError
	if errors.As(err, &failed) {
		return protocol.Response{Index: failed.Index, Code: failed.Code}
	}
	return response
}
