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

package wasm

import (
	"fmt"
	"os"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/external-secrets/external-secrets/runtime/template/v2/inline"
	"github.com/external-secrets/external-secrets/runtime/template/v2/render"
)

// The benchmarks of both renderers. Run them with `make bench.template`: `make test` runs
// under the race detector, where their numbers mean nothing.
//
// One operation is one session: open, its calls, close. For wasm, sandbox-MiB is the most
// memory that a sandbox took, which is what --template-render-memory must cover.

// benchRoom is the memory of a sandbox under benchmark, in MiB: no workload here reaches it.
const benchRoom = 1024

type benchRenderer struct {
	name     string
	renderer render.Renderer
}

func benchRenderers(b *testing.B) []benchRenderer {
	return []benchRenderer{
		{"inline", inline.New("", "", 0)},
		{"wasm", limited(b, Options{Slots: 1, MemoryMiB: benchRoom})},
	}
}

// benchSession runs one session for each iteration.
func benchSession(b *testing.B, renderer render.Renderer, calls func(s render.Session) error) {
	b.Helper()
	b.ReportAllocs()
	peak := 0
	for b.Loop() {
		s := renderer.Open(b.Context())
		if err := calls(s); err != nil {
			b.Fatal(err)
		}
		// Between two calls the sandbox program waits, so nothing grows its memory here.
		if sandbox, ok := s.(*session); ok {
			peak = max(peak, len(sandbox.memory.buffer))
		}
		s.Close()
	}
	if peak > 0 {
		b.ReportMetric(float64(peak)/(1<<20), "sandbox-MiB")
	}
}

// benchData returns n provider values of 48 bytes: the data grows with the entries.
func benchData(n int) map[string][]byte {
	data := make(map[string][]byte, n)
	for i := range n {
		data[fmt.Sprintf("k%04d", i)] = []byte("v" + strings.Repeat("x", 47))
	}
	return data
}

// benchTemplates returns the templates of n entries on one target: one template for each
// entry as Values, one template for all of them as KeysAndValues.
func benchTemplates(n int, target string, as render.TemplateAs) []render.Template {
	if as == render.KeysAndValues {
		return []render.Template{{Text: "{{ range $k, $v := . }}{{ $k }}: {{ $v }}\n{{ end }}", Target: target, TemplateAs: as}}
	}
	templates := make([]render.Template, n)
	for i := range templates {
		key := fmt.Sprintf("k%04d", i)
		templates[i] = render.Template{Text: "{{ ." + key + " }}", Target: target, Key: key, TemplateAs: as}
	}
	return templates
}

// benchTarget is one kind of target: a Secret takes three, a Manifest takes text targets and paths.
type benchTarget struct {
	name     string
	manifest bool
	target   string
}

func (t benchTarget) render(s render.Session, data map[string][]byte, templates []render.Template) (err error) {
	if t.manifest {
		_, err = s.RenderManifest(data, templates)
	} else {
		_, _, _, err = s.RenderSecret(data, templates)
	}
	return err
}

var (
	benchSecretData   = benchTarget{"secret-data", false, render.TargetData}
	benchManifestPath = benchTarget{"manifest-path", true, "spec.config"}
	benchTargets      = []benchTarget{
		benchSecretData,
		{"secret-labels", false, render.TargetLabels},
		{"secret-annotations", false, render.TargetAnnotations},
		{"manifest-data", true, render.TargetData},
		benchManifestPath,
	}
)

// BenchmarkRender is one render of 1 to 400 entries. One entry shows what a session costs
// before it renders anything.
func BenchmarkRender(b *testing.B) {
	for _, r := range benchRenderers(b) {
		for _, target := range benchTargets {
			for _, as := range []render.TemplateAs{render.Values, render.KeysAndValues} {
				for _, n := range []int{1, 50, 100, 200, 400} {
					data, templates := benchData(n), benchTemplates(n, target.target, as)
					b.Run(fmt.Sprintf("%s/%s/%s/%d", r.name, target.name, as, n), func(b *testing.B) {
						benchSession(b, r.renderer, func(s render.Session) error { return target.render(s, data, templates) })
					})
				}
			}
		}
	}
}

// BenchmarkRewrites is an object with one to five rewrites of 100 keys, then 100 templates:
// every call runs in the sandbox that the first one started.
func BenchmarkRewrites(b *testing.B) {
	data, templates := benchData(100), benchTemplates(100, render.TargetData, render.Values)
	keys := make([]string, 0, len(data))
	for key := range data {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	rewrite := []render.KeyRewrite{{Regexp: &render.RegexpRewrite{Source: "^k(.*)$", Target: "key-$1"}}}

	for _, r := range benchRenderers(b) {
		for rewrites := 1; rewrites <= 5; rewrites++ {
			b.Run(fmt.Sprintf("%s/%d", r.name, rewrites), func(b *testing.B) {
				benchSession(b, r.renderer, func(s render.Session) error {
					for range rewrites {
						if _, err := s.RewriteKeys(keys, rewrite); err != nil {
							return err
						}
					}
					return benchSecretData.render(s, data, templates)
				})
			})
		}
	}
}

// BenchmarkSessionCalls is one session with many renders of 100 entries: it shows whether a
// sandbox needs more memory as it serves more calls.
func BenchmarkSessionCalls(b *testing.B) {
	data, templates := benchData(100), benchTemplates(100, render.TargetData, render.Values)
	for _, r := range benchRenderers(b) {
		for _, calls := range []int{1, 10, 100} {
			b.Run(fmt.Sprintf("%s/%d", r.name, calls), func(b *testing.B) {
				benchSession(b, r.renderer, func(s render.Session) error {
					for range calls {
						if err := benchSecretData.render(s, data, templates); err != nil {
							return err
						}
					}
					return nil
				})
			})
		}
	}
}

// BenchmarkKeysAndValuesOutput is one KeysAndValues template whose output the engine parses
// as YAML, up to the cap of one output. A dense output has the most entries for its size.
func BenchmarkKeysAndValuesOutput(b *testing.B) {
	// lines returns YAML entries of width bytes each, up to size bytes.
	lines := func(size, width int) string {
		var out strings.Builder
		for i := range size / width {
			key := fmt.Sprintf("k%06d: ", i)
			out.WriteString(key + strings.Repeat("1", width-len(key)-1) + "\n")
		}
		return out.String()
	}
	outputs := []struct {
		name string
		text string
	}{
		{"64KiB", lines(64<<10, 256)},
		{"256KiB", lines(256<<10, 256)},
		{"1MiB", lines(1<<20-256, 256)},
		{"dense-100KiB", lines(100<<10, 10)},
		{"dense-1MiB", lines(1<<20-10, 10)},
	}

	for _, r := range benchRenderers(b) {
		for _, target := range []benchTarget{benchSecretData, benchManifestPath} {
			for _, output := range outputs {
				templates := []render.Template{{Text: output.text, Target: target.target, TemplateAs: render.KeysAndValues}}
				b.Run(fmt.Sprintf("%s/%s/%s", r.name, target.name, output.name), func(b *testing.B) {
					benchSession(b, r.renderer, func(s render.Session) error { return target.render(s, nil, templates) })
				})
			}
		}
	}
}

// BenchmarkParseInTemplate is one provider value of JSON that a template parses with fromJson
// or fromYaml, or that a merge rewrite extracts: all three parse inside the sandbox.
func BenchmarkParseInTemplate(b *testing.B) {
	// document returns a JSON object of about size bytes: string values of 48 bytes.
	document := func(size int) []byte {
		var out strings.Builder
		out.WriteString("{")
		for i := 0; out.Len() < size-64; i++ {
			fmt.Fprintf(&out, `"k%06d":"%s",`, i, strings.Repeat("x", 48))
		}
		out.WriteString(`"last":"value"}`)
		return []byte(out.String())
	}
	inTemplate := func(function string) func(render.Session, map[string][]byte) error {
		templates := []render.Template{{Text: "{{ (" + function + " .doc).last }}", Target: render.TargetData, Key: "k", TemplateAs: render.Values}}
		return func(s render.Session, data map[string][]byte) error {
			return benchSecretData.render(s, data, templates)
		}
	}
	parsers := []struct {
		name  string
		calls func(render.Session, map[string][]byte) error
	}{
		{"fromJson", inTemplate("fromJson")},
		{"fromYaml", inTemplate("fromYaml")},
		{"merge", func(s render.Session, data map[string][]byte) error {
			_, err := s.MergeSecretMap(data, render.MergeRewrite{})
			return err
		}},
	}

	for _, r := range benchRenderers(b) {
		for _, parser := range parsers {
			for _, size := range []int{100 << 10, 1 << 20} {
				data := map[string][]byte{"doc": document(size)}
				b.Run(fmt.Sprintf("%s/%s/%dKiB", r.name, parser.name, size>>10), func(b *testing.B) {
					benchSession(b, r.renderer, func(s render.Session) error { return parser.calls(s, data) })
				})
			}
		}
	}
}

// BenchmarkDataSize is one template on an object whose provider data grows: values of 64 KiB,
// 1 MiB to 16 MiB in total. A sandbox receives all the data of its object, whatever the
// templates read.
func BenchmarkDataSize(b *testing.B) {
	templates := []render.Template{{Text: "{{ len .k0000 }}", Target: render.TargetData, Key: "k", TemplateAs: render.Values}}
	for _, r := range benchRenderers(b) {
		for _, mib := range []int{1, 4, 8, 16} {
			data := make(map[string][]byte, mib*16)
			for i := range mib * 16 {
				data[fmt.Sprintf("k%04d", i)] = []byte(strings.Repeat("x", 64<<10))
			}
			b.Run(fmt.Sprintf("%s/%dMiB", r.name, mib), func(b *testing.B) {
				benchSession(b, r.renderer, func(s render.Session) error { return benchSecretData.render(s, data, templates) })
			})
		}
	}
}

// BenchmarkNew is what a controller pays once for the wasm renderer: the time to compile the
// sandbox program, and the memory that the compiled program keeps (kept-MiB, on Linux).
func BenchmarkNew(b *testing.B) {
	b.ReportAllocs()
	kept := 0
	for b.Loop() {
		b.StopTimer()
		before := residentBytes()
		b.StartTimer()
		r, err := New(b.Context(), Options{Slots: 1, MemoryMiB: MinMemoryMiB})
		if err != nil {
			b.Fatal(err)
		}
		b.StopTimer()
		kept = max(kept, residentBytes()-before)
		_ = r.Close(b.Context())
		b.StartTimer()
	}
	if kept > 0 {
		b.ReportMetric(float64(kept)/(1<<20), "kept-MiB")
	}
}

// residentBytes returns the memory that this process holds once it gave back what it freed,
// or 0 where /proc does not say.
func residentBytes() int {
	debug.FreeOSMemory()
	statm, _ := os.ReadFile("/proc/self/statm")
	var size, resident int
	if _, err := fmt.Sscan(string(statm), &size, &resident); err != nil {
		return 0
	}
	return resident * os.Getpagesize()
}

// BenchmarkDefaults is what the default flags of the controller add to its memory. One
// operation starts the wasm renderer with 2 slots of 64 MiB, then two workers run 200 sessions
// of 100 templates each. The metrics count from what the process held before: start-MiB is the
// most it held while the renderer started, peak-MiB the most it ever held, and end-MiB what it
// holds at the end. Run it alone, on Linux, with `make bench.template BENCH=Defaults`.
func BenchmarkDefaults(b *testing.B) {
	// status returns a line of /proc/self/status in MiB: VmRSS is now, VmHWM is the peak.
	status := func(name string) float64 {
		text, _ := os.ReadFile("/proc/self/status")
		_, line, _ := strings.Cut(string(text), name+":")
		var kb float64
		_, _ = fmt.Sscan(line, &kb)
		return kb / 1024
	}
	data, templates := benchData(100), benchTemplates(100, render.TargetData, render.Values)
	before := status("VmRSS")
	for b.Loop() {
		renderer := limited(b, Options{Slots: 2, MemoryMiB: 64})
		b.ReportMetric(status("VmHWM")-before, "start-MiB")
		var workers sync.WaitGroup
		for range 2 {
			workers.Go(func() {
				for range 200 {
					s := renderer.Open(b.Context())
					if err := benchSecretData.render(s, data, templates); err != nil {
						b.Error(err)
					}
					s.Close()
				}
			})
		}
		workers.Wait()
	}
	b.ReportMetric(status("VmHWM")-before, "peak-MiB")
	b.ReportMetric(status("VmRSS")-before, "end-MiB")
}

// BenchmarkSlots is the wasm renderer when every processor asks for a session at once: it
// shows what one more slot brings.
func BenchmarkSlots(b *testing.B) {
	data, templates := benchData(100), benchTemplates(100, render.TargetData, render.Values)
	for _, slots := range []int{1, 2, 4, 8} {
		renderer := limited(b, Options{Slots: slots, MemoryMiB: benchRoom})
		b.Run(strconv.Itoa(slots), func(b *testing.B) {
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					s := renderer.Open(b.Context())
					if err := benchSecretData.render(s, data, templates); err != nil {
						b.Error(err)
					}
					s.Close()
				}
			})
		})
	}
}
