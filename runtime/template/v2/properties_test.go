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

package template

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFromProperties(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    map[string]any
		wantErr string
	}{
		{
			name:  "empty input",
			input: "",
			want:  map[string]any{},
		},
		{
			name: "separators and whitespace",
			input: `
key1=value1
key2 = value2
key3 : value3
key4   value4
url=https://example.com:8080/path?a=1&b=2
`,
			want: map[string]any{
				"key1": "value1",
				"key2": "value2",
				"key3": "value3",
				"key4": "value4",
				"url":  "https://example.com:8080/path?a=1&b=2",
			},
		},
		{
			name: "comments, blank lines, CRLF, and UTF-8 BOM",
			input: "\uFEFF# hash comment\r\n" +
				"  ! bang comment \\\r\n" +
				"not_a_continuation=yes\r\n" +
				"   \t\f  \r\n" +
				"a=1\r" +
				"b=2",
			want: map[string]any{
				"not_a_continuation": "yes",
				"a":                  "1",
				"b":                  "2",
			},
		},
		{
			name: "empty values",
			input: `
empty1=
empty2:
keyonly
`,
			want: map[string]any{
				"empty1":  "",
				"empty2":  "",
				"keyonly": "",
			},
		},
		{
			name: "line continuations and trailing backslashes",
			input: "multi = hello \\\n    world \\\n    !\n" +
				"even = foo\\\\\n" +
				"next = bar\n" +
				"odd = baz\\\\\\\n    qux\n",
			want: map[string]any{
				"multi": "hello world !",
				"even":  "foo\\",
				"next":  "bar",
				"odd":   "baz\\qux",
			},
		},
		{
			name: "escapes in keys and values",
			input: `key\=with\:sep\ space = val\t\n\r\f\\\#\!
unicode = \u0041\u4e2d
unknown_esc = \a\b
`,
			want: map[string]any{
				"key=with:sep space": "val\t\n\r\f\\#!",
				"unicode":            "A中",
				"unknown_esc":        "ab",
			},
		},
		{
			name: "duplicate keys overwrite earlier value",
			input: `
dup=first
dup=second
`,
			want: map[string]any{
				"dup": "second",
			},
		},
		{
			name:    "short unicode escape",
			input:   `bad=\u123`,
			wantErr: "invalid unicode escape",
		},
		{
			name:    "invalid hex unicode escape",
			input:   `bad=\uZZZZ`,
			wantErr: "invalid unicode escape",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := fromProperties(tc.input)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}
