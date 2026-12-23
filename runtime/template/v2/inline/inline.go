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

// Package inline is the renderer that runs the engine in the calling goroutine. It is the
// fastest one, and it enforces nothing: Go cannot stop a goroutine or cap its memory, so this
// renderer only checks its deadline between two templates. It has no slots.
package inline

import (
	"context"
	"errors"
	"time"

	tpldiag "github.com/external-secrets/external-secrets/runtime/template/diagnostics"
	"github.com/external-secrets/external-secrets/runtime/template/v2/funcs"
	"github.com/external-secrets/external-secrets/runtime/template/v2/render"
)

// Renderer provides inline sessions.
type Renderer struct {
	engine  funcs.Engine
	timeout time.Duration
}

// New returns an inline renderer. The delimiters apply to the templates of a target; empty
// means {{ and }}. timeout is the total time the calls of one session may take; zero disables it.
func New(leftDelim, rightDelim string, timeout time.Duration) *Renderer {
	return &Renderer{engine: funcs.Engine{LeftDelim: leftDelim, RightDelim: rightDelim}, timeout: timeout}
}

// Open returns a session. Its clock starts at its first call.
func (r *Renderer) Open(ctx context.Context) render.Session {
	return &session{renderer: r, ctx: ctx, cancel: func() {}}
}

type session struct {
	renderer *Renderer
	ctx      context.Context
	cancel   context.CancelFunc
	started  bool
}

// begin starts the clock at the first call, and refuses a call after the deadline.
func (s *session) begin() error {
	if !s.started && s.renderer.timeout > 0 {
		s.ctx, s.cancel = context.WithTimeout(s.ctx, s.renderer.timeout)
	}
	s.started = true
	return s.ended()
}

// ended names why the session's context ended, if it did.
func (s *session) ended() error {
	switch {
	case s.ctx.Err() == nil:
		return nil
	case errors.Is(s.ctx.Err(), context.DeadlineExceeded):
		return &render.TemplateError{Index: render.NoIndex, Code: tpldiag.TimeBudget}
	default:
		return &render.TemplateError{Index: render.NoIndex, Code: tpldiag.Crashed}
	}
}

func (s *session) FilterKeys(keys []string, matchRegexp string) (render.FilteredKeys, error) {
	if err := s.begin(); err != nil {
		return nil, err
	}
	return s.renderer.engine.FilterKeys(keys, matchRegexp)
}

func (s *session) RewriteKeys(keys []string, rewrites []render.KeyRewrite) (render.RewrittenKeys, error) {
	if err := s.begin(); err != nil {
		return nil, err
	}
	return s.renderer.engine.RewriteKeys(keys, rewrites)
}

func (s *session) MergeSecretMap(secretMap map[string][]byte, merge render.MergeRewrite) (render.MergedSecretMap, error) {
	if err := s.begin(); err != nil {
		return nil, err
	}
	return s.renderer.engine.MergeSecretMap(secretMap, merge)
}

func (s *session) RenderSecret(providerData map[string][]byte, templates []render.Template) (
	render.TemplatedData, render.TemplatedLabels, render.TemplatedAnnotations, error) {
	if err := s.begin(); err != nil {
		return nil, nil, nil, err
	}
	data, labels, annotations, err := s.renderer.engine.RenderSecret(s.ctx, providerData, templates)
	if err != nil {
		return nil, nil, nil, s.named(err)
	}
	return data, labels, annotations, nil
}

func (s *session) RenderManifest(providerData map[string][]byte, templates []render.Template) (render.TemplatedManifest, error) {
	if err := s.begin(); err != nil {
		return nil, err
	}
	values, err := s.renderer.engine.RenderManifest(s.ctx, providerData, templates)
	if err != nil {
		return nil, s.named(err)
	}
	return funcs.DecodeManifest(templates, values)
}

// named replaces the engine's error by the reason the context ended for, when it did: the
// engine cannot tell a deadline from a shutdown.
func (s *session) named(err error) error {
	if ended := s.ended(); ended != nil {
		return ended
	}
	return err
}

func (s *session) Close() {
	s.cancel()
}
