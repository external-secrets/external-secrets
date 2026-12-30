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

// Package wasm is the renderer that runs the engine in one WebAssembly sandbox per session,
// inside the calling process. wazero hosts the sandbox and enforces what Go cannot: it stops
// the sandbox program at the deadline, even in the middle of a loop, and it caps its memory.
// The sandbox has no network and no file system, and no session sees the memory of another.
package wasm

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/asn1"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"

	tpldiag "github.com/external-secrets/external-secrets/runtime/template/diagnostics"
	"github.com/external-secrets/external-secrets/runtime/template/v2/funcs"
	"github.com/external-secrets/external-secrets/runtime/template/v2/render"
	"github.com/external-secrets/external-secrets/runtime/template/v2/sprig"
	"github.com/external-secrets/external-secrets/runtime/template/v2/wasm/protocol"

	_ "embed" // the sandbox program
)

// engineModule is the engine, compiled to WebAssembly from ./guest. It is not in git:
// "make generate" builds it, and a build without it stops here.
//
//go:embed engine.wasm
var engineModule []byte

const (
	// MinMemoryMiB is the least memory a sandbox can have: the program needs most of it to start.
	MinMemoryMiB = 16
	// MaxMemoryMiB is all the memory that WebAssembly can address: 4 GiB.
	MaxMemoryMiB = 4096

	// pageBytes is the size of a page of WebAssembly memory: 64 KiB.
	pageBytes = 64 << 10
)

// Options are the limits of a renderer.
type Options struct {
	// LeftDelim and RightDelim delimit the actions of a target's templates. Empty means {{ and }}.
	LeftDelim, RightDelim string
	// Timeout is the total time the calls of one session may take, counted from the moment
	// the session gets its slot. Zero disables it.
	Timeout time.Duration
	// Slots is the number of sessions that run at the same time.
	Slots int
	// MemoryMiB is the memory of one session's sandbox.
	MemoryMiB int
}

// Renderer provides sessions that run in a sandbox.
type Renderer struct {
	runtime  wazero.Runtime
	compiled wazero.CompiledModule
	options  Options
	slots    chan struct{}
}

// New compiles the sandbox program, which takes seconds, and returns the renderer. ctx is not
// kept. Call Close to free what the renderer holds.
func New(ctx context.Context, options Options) (*Renderer, error) {
	return newRenderer(ctx, engineModule, options)
}

func newRenderer(ctx context.Context, module []byte, options Options) (*Renderer, error) {
	if options.Slots < 1 {
		return nil, errors.New("the wasm renderer needs at least one slot")
	}
	if options.MemoryMiB < MinMemoryMiB || options.MemoryMiB > MaxMemoryMiB {
		return nil, fmt.Errorf("the memory of a sandbox must be between %d and %d MiB", MinMemoryMiB, MaxMemoryMiB)
	}

	rt := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfig().WithCloseOnContextDone(true))
	r := &Renderer{runtime: rt, options: options, slots: make(chan struct{}, options.Slots)}

	if _, err := wasi_snapshot_preview1.Instantiate(ctx, rt); err != nil {
		return nil, errors.Join(err, rt.Close(ctx))
	}
	_, err := rt.NewHostModuleBuilder("eso").
		NewFunctionBuilder().WithFunc(rsaKey).Export("rsa_key").
		NewFunctionBuilder().WithFunc(dsaKey).Export("dsa_key").
		NewFunctionBuilder().WithFunc(scryptKey).Export("scrypt_key").
		Instantiate(ctx)
	if err != nil {
		return nil, errors.Join(err, rt.Close(ctx))
	}
	if r.compiled, err = rt.CompileModule(ctx, module); err != nil {
		return nil, errors.Join(err, rt.Close(ctx))
	}
	// A sandbox that cannot get the memory it starts with would fail every session.
	for _, memory := range r.compiled.ExportedMemories() {
		if needed := uint64(memory.Min()) * pageBytes; needed > uint64(options.MemoryMiB)<<20 {
			return nil, errors.Join(fmt.Errorf("the sandbox program needs %d bytes of memory to start", needed), rt.Close(ctx))
		}
	}
	return r, nil
}

// memory is the linear memory of one sandbox. It refuses to grow past its limit and remembers
// that it did: this is how the renderer knows that a sandbox stopped at its memory cap.
//
// shortcut: at 4096 MiB the limit is the address space, and wazero refuses a growth past it
// without asking, so such a sandbox reports Crashed; handle it if someone runs with 4096.
type memory struct {
	buffer  []byte
	limit   uint64
	refused bool
}

// Reallocate grows the memory to size bytes, the way wazero grows its own.
func (m *memory) Reallocate(size uint64) []byte {
	if size > m.limit {
		m.refused = true
		return nil
	}
	if size > uint64(len(m.buffer)) {
		m.buffer = append(m.buffer, make([]byte, size-uint64(len(m.buffer)))...)
	}
	return m.buffer[:size]
}

func (m *memory) Free() { m.buffer = nil }

// Close frees the compiled sandbox program and stops every sandbox that still runs.
func (r *Renderer) Close(ctx context.Context) error {
	return r.runtime.Close(ctx)
}

// The three functions below run in the calling process, because WebAssembly makes them too
// slow or too memory-hungry. Their cost does not depend on what the template passes. Each
// checks the deadline before it starts, and returns 0 when it refuses.

func rsaKey(ctx context.Context, m api.Module, bits, out, size uint32) uint32 {
	// The sandbox program asks for these two sizes only. Any other could cost without bound.
	if ctx.Err() != nil || (bits != 2048 && bits != 4096) {
		return 0
	}
	key, err := sprig.GenerateRSAKey(int(bits))
	if err != nil {
		return 0
	}
	return put(m, out, size, x509.MarshalPKCS1PrivateKey(key))
}

func dsaKey(ctx context.Context, m api.Module, out, size uint32) uint32 {
	if ctx.Err() != nil {
		return 0
	}
	key, err := sprig.GenerateDSAKey()
	if err != nil {
		return 0
	}
	encoded, err := asn1.Marshal(sprig.DSAKeyFormat{P: key.P, Q: key.Q, G: key.G, Y: key.Y, X: key.X})
	if err != nil {
		return 0
	}
	return put(m, out, size, encoded)
}

func scryptKey(ctx context.Context, m api.Module, password, passwordLen, salt, saltLen, out, size uint32) uint32 {
	if ctx.Err() != nil {
		return 0
	}
	passwordBytes, ok := m.Memory().Read(password, passwordLen)
	if !ok {
		return 0
	}
	saltBytes, ok := m.Memory().Read(salt, saltLen)
	if !ok {
		return 0
	}
	key, err := sprig.ScryptKey(passwordBytes, saltBytes)
	if err != nil {
		return 0
	}
	return put(m, out, size, key)
}

// put writes a result into the memory of the sandbox, in the room the sandbox program gave.
func put(m api.Module, out, size uint32, result []byte) uint32 {
	if uint64(len(result)) > uint64(size) || !m.Memory().Write(out, result) {
		return 0
	}
	return uint32(len(result)) //nolint:gosec // at most size
}

// Open returns a session. It takes its slot and starts its sandbox at its first call, so a
// session that nothing calls costs nothing.
func (r *Renderer) Open(ctx context.Context) render.Session {
	return &session{renderer: r, parent: ctx}
}

type session struct {
	renderer *Renderer
	parent   context.Context

	// Set when the sandbox starts.
	ctx    context.Context
	cancel context.CancelFunc
	stdin  *io.PipeWriter
	stdout *bufio.Reader
	memory *memory
	done   chan struct{} // closed when the sandbox is gone and its slot is free

	closed bool
	failed error // once the sandbox stopped: what every later call returns
}

func failure(code tpldiag.Code) error {
	return &render.TemplateError{Index: render.NoIndex, Code: code}
}

// start waits for a slot, then starts the clock and the sandbox.
func (s *session) start() error {
	r := s.renderer
	select {
	case r.slots <- struct{}{}:
	case <-s.parent.Done():
		return failure(tpldiag.Crashed)
	}

	// Waiting for the slot consumed no time: the clock starts here.
	if r.options.Timeout > 0 {
		s.ctx, s.cancel = context.WithTimeout(s.parent, r.options.Timeout)
	} else {
		s.ctx, s.cancel = context.WithCancel(s.parent)
	}

	stdinReader, stdinWriter := io.Pipe()
	stdoutReader, stdoutWriter := io.Pipe()
	s.stdin, s.stdout, s.done = stdinWriter, bufio.NewReader(stdoutReader), make(chan struct{})
	s.memory = &memory{limit: uint64(r.options.MemoryMiB) << 20} //nolint:gosec // New refuses a negative size
	sandbox := experimental.WithMemoryAllocator(s.ctx, experimental.MemoryAllocatorFunc(func(_, _ uint64) experimental.LinearMemory { return s.memory }))

	// Between two calls the sandbox program waits for a request, where wazero cannot stop
	// it. Closing its input does, so a session that nobody closes ends at its deadline.
	context.AfterFunc(s.ctx, func() { _ = stdinWriter.Close() })

	// No stderr: nothing reads what the sandbox program says about itself.
	config := wazero.NewModuleConfig().
		WithName(""). // sandboxes of one renderer have no name, so that several can run
		WithArgs("engine", r.options.LeftDelim, r.options.RightDelim).
		WithEnv("TZ", os.Getenv("TZ")).
		WithStdin(stdinReader).WithStdout(stdoutWriter).
		WithSysWalltime().WithSysNanotime().
		WithRandSource(rand.Reader)

	go func() {
		defer close(s.done)
		defer func() { <-r.slots }()
		// This call returns when the sandbox program ends: it serves requests until then.
		module, err := r.runtime.InstantiateModule(sandbox, r.compiled, config)
		if module != nil {
			_ = module.Close(context.Background())
		}
		// Unblock the session, whichever side of a call it waits on.
		_ = stdoutWriter.CloseWithError(errors.Join(io.ErrUnexpectedEOF, err))
		_ = stdinReader.Close()
	}()
	return nil
}

// stop destroys the sandbox and waits until its memory and its slot are free.
func (s *session) stop() {
	if s.done == nil {
		return
	}
	s.cancel()
	<-s.done
}

// call sends one request to the sandbox program and reads its response.
func (s *session) call(request *protocol.Request) (*protocol.Response, error) {
	switch {
	case s.failed != nil:
		return nil, s.failed
	case s.closed:
		return nil, failure(tpldiag.Crashed)
	case s.done == nil:
		if err := s.start(); err != nil {
			return nil, err
		}
	}

	response, err := s.exchange(request)
	if err != nil {
		s.failed = s.diagnose()
		return nil, s.failed
	}
	if response.Code != 0 {
		return nil, &render.TemplateError{Index: response.Index, Code: response.Code}
	}
	return response, nil
}

func (s *session) exchange(request *protocol.Request) (*protocol.Response, error) {
	if err := protocol.WriteFrame(s.stdin, "", request); err != nil {
		return nil, err
	}
	if err := skipToMarker(s.stdout); err != nil {
		return nil, err
	}
	// A response cannot be larger than the memory of the sandbox that holds it.
	limit := min(s.memory.limit, math.MaxUint32)
	var response protocol.Response
	if err := protocol.ReadFrame(s.stdout, uint32(limit), &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// skipToMarker discards what the sandbox program printed before a response.
func skipToMarker(r *bufio.Reader) error {
	for matched := 0; matched < len(protocol.Marker); {
		b, err := r.ReadByte()
		switch {
		case err != nil:
			return err
		case b == protocol.Marker[matched]:
			matched++
		case b == protocol.Marker[0]: // the first byte of the marker occurs nowhere inside it
			matched = 1
		default:
			matched = 0
		}
	}
	return nil
}

// diagnose destroys a sandbox that failed to answer, and names why from what the renderer
// itself observed. Nothing the sandbox program wrote reaches the caller.
func (s *session) diagnose() error {
	// Read before stop cancels the context: a passed deadline stays a passed deadline.
	deadline := errors.Is(s.ctx.Err(), context.DeadlineExceeded)
	s.stop()
	switch {
	case deadline || errors.Is(s.ctx.Err(), context.DeadlineExceeded):
		return failure(tpldiag.TimeBudget)
	case s.memory.refused:
		return failure(tpldiag.MemoryLimit)
	default:
		return failure(tpldiag.Crashed)
	}
}

func (s *session) FilterKeys(keys []string, matchRegexp string) (render.FilteredKeys, error) {
	response, err := s.call(&protocol.Request{Op: protocol.OpFilterKeys, Keys: keys, Regexp: matchRegexp})
	if err != nil {
		return nil, err
	}
	return response.Keys, nil
}

func (s *session) RewriteKeys(keys []string, rewrites []render.KeyRewrite) (render.RewrittenKeys, error) {
	response, err := s.call(&protocol.Request{Op: protocol.OpRewriteKeys, Keys: keys, Rewrites: rewrites})
	if err != nil {
		return nil, err
	}
	return response.Keys, nil
}

func (s *session) MergeSecretMap(secretMap map[string][]byte, merge render.MergeRewrite) (render.MergedSecretMap, error) {
	response, err := s.call(&protocol.Request{Op: protocol.OpMergeSecretMap, SecretMap: secretMap, Merge: merge})
	if err != nil {
		return nil, err
	}
	return response.SecretMap, nil
}

func (s *session) RenderSecret(providerData map[string][]byte, templates []render.Template) (
	render.TemplatedData, render.TemplatedLabels, render.TemplatedAnnotations, error) {
	response, err := s.call(&protocol.Request{Op: protocol.OpRenderSecret, SecretMap: providerData, Templates: templates})
	if err != nil {
		return nil, nil, nil, err
	}
	return response.SecretMap, response.Labels, response.Annotations, nil
}

func (s *session) RenderManifest(providerData map[string][]byte, templates []render.Template) (render.TemplatedManifest, error) {
	response, err := s.call(&protocol.Request{Op: protocol.OpRenderManifest, SecretMap: providerData, Templates: templates})
	if err != nil {
		return nil, err
	}
	return funcs.DecodeManifest(templates, response.Values)
}

// Close destroys the sandbox and frees the slot. A second call does nothing.
func (s *session) Close() {
	s.closed = true
	s.stop()
}
