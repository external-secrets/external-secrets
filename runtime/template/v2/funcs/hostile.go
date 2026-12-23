//go:build esosandboxtest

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

package funcs

import (
	"os"
	"strings"
)

// These functions exist only in the engine that "make test.sandbox" builds. Each does what
// no function of ESO may do, so that the tests can check that a renderer which claims to
// enforce limits survives it. They must never be part of a released build.
func init() {
	tplFuncs["hostileSpin"] = func() string {
		for {
		}
	}
	tplFuncs["hostileAllocate"] = func() string {
		var held [][]byte
		for {
			held = append(held, make([]byte, 1<<20))
		}
	}
	tplFuncs["hostileRecurse"] = hostileRecurse
	tplFuncs["hostileExit"] = func() string {
		os.Exit(3)
		return ""
	}
	tplFuncs["hostilePanic"] = func() string {
		// A panic in another goroutine: text/template cannot recover it.
		done := make(chan struct{})
		go func() { panic("hostile") }()
		<-done
		return ""
	}
	// hostilePrint writes what a careless function could print, including the start of a
	// response, and megabytes of text on both outputs.
	tplFuncs["hostilePrint"] = func(text string) string {
		noise := strings.Repeat(text, 1<<20/max(len(text), 1))
		os.Stdout.WriteString(noise)
		os.Stderr.WriteString(noise)
		return "printed"
	}
}

func hostileRecurse(depth int) int {
	var frame [1024]byte
	return hostileRecurse(depth+1) + int(frame[depth%len(frame)])
}
