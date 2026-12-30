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

package esutils

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	v1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	esv1alpha1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1alpha1"
	esmetav1 "github.com/external-secrets/external-secrets/apis/meta/v1"
)

const (
	keyWithEmojis              string = "😀foo😁bar😂baz😈bing"
	keyWithInvalidChars        string = "some-array[0].entity"
	keyWithEncodedInvalidChars string = "some-array_U005b_0_U005d_.entity"
)

func TestObjectHash(t *testing.T) {
	tests := []struct {
		name  string
		input any
		want  string
	}{
		{
			name:  "A nil should be still working",
			input: nil,
			want:  "c461202a18e99215f121936fb2452e03843828e448a00a53f285a6fc",
		},
		{
			name:  "We accept a simple scalar value, i.e. string",
			input: "hello there",
			want:  "f78681ec611ebaeea0689bff6c7812a83ff98a7faba986d9af76c999",
		},
		{
			name: "A complex object like a secret is not an issue",
			input: v1.Secret{Data: map[string][]byte{
				"xx": []byte("yyy"),
			}},
			want: "9c717e13e4281db3cdad3f56c6e7faab1d7029c4b4fbbf12fbec9b1e",
		},
		{
			name: "map also works",
			input: map[string][]byte{
				"foo": []byte("value1"),
				"bar": []byte("value2"),
			},
			want: "1bed8bcbcb4547ffe19a19cd47d9078e84aa6598266d86b99f992d64",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ObjectHash(tt.input); got != tt.want {
				t.Errorf("ObjectHash() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestIsNil(t *testing.T) {
	tbl := []struct {
		name string
		val  any
		exp  bool
	}{
		{
			name: "simple nil val",
			val:  nil,
			exp:  true,
		},
		{
			name: "nil slice",
			val:  (*[]struct{})(nil),
			exp:  true,
		},
		{
			name: "struct pointer",
			val:  &testing.T{},
			exp:  false,
		},
		{
			name: "struct",
			val:  testing.T{},
			exp:  false,
		},
		{
			name: "slice of struct",
			val:  []struct{}{{}},
			exp:  false,
		},
		{
			name: "slice of ptr",
			val:  []*testing.T{nil},
			exp:  false,
		},
		{
			name: "slice",
			val:  []struct{}(nil),
			exp:  false,
		},
		{
			name: "int default value",
			val:  0,
			exp:  false,
		},
		{
			name: "empty str",
			val:  "",
			exp:  false,
		},
		{
			name: "func",
			val: func() {
				// noop for testing and to make linter happy
			},
			exp: false,
		},
		{
			name: "channel",
			val:  make(chan struct{}),
			exp:  false,
		},
		{
			name: "map",
			val:  map[string]string{},
			exp:  false,
		},
	}

	for _, row := range tbl {
		t.Run(row.name, func(t *testing.T) {
			res := IsNil(row.val)
			if res != row.exp {
				t.Errorf("IsNil(%#v)=%t, expected %t", row.val, res, row.exp)
			}
		})
	}
}

func TestConvertKeys(t *testing.T) {
	type args struct {
		strategy esv1.ExternalSecretConversionStrategy
		in       map[string][]byte
	}
	tests := []struct {
		name    string
		args    args
		want    map[string][]byte
		wantErr bool
	}{
		{
			name: "convert with special chars",
			args: args{
				strategy: esv1.ExternalSecretConversionDefault,
				in: map[string][]byte{
					"foo$bar%baz*bing": []byte(`noop`),
				},
			},
			want: map[string][]byte{
				"foo_bar_baz_bing": []byte(`noop`),
			},
		},
		{
			name: "error on collision",
			args: args{
				strategy: esv1.ExternalSecretConversionDefault,
				in: map[string][]byte{
					"foo$bar%baz*bing": []byte(`noop`),
					"foo_bar_baz$bing": []byte(`noop`),
				},
			},
			wantErr: true,
		},
		{
			name: "convert path",
			args: args{
				strategy: esv1.ExternalSecretConversionDefault,
				in: map[string][]byte{
					"/foo/bar/baz/bing": []byte(`noop`),
					"foo/bar/baz/bing/": []byte(`noop`),
				},
			},
			want: map[string][]byte{
				"_foo_bar_baz_bing": []byte(`noop`),
				"foo_bar_baz_bing_": []byte(`noop`),
			},
		},
		{
			name: "convert unicode",
			args: args{
				strategy: esv1.ExternalSecretConversionUnicode,
				in: map[string][]byte{
					keyWithEmojis: []byte(`noop`),
				},
			},
			want: map[string][]byte{
				"_U1f600_foo_U1f601_bar_U1f602_baz_U1f608_bing": []byte(`noop`),
			},
		},
		{
			// An omitted conversionStrategy must behave as Default, otherwise
			// the key keeps characters a Secret cannot hold. See issue #6797.
			name: "empty strategy converts as Default",
			args: args{
				strategy: "",
				in: map[string][]byte{
					"foo$bar%baz*bing": []byte(`noop`),
				},
			},
			want: map[string][]byte{
				"foo_bar_baz_bing": []byte(`noop`),
			},
		},
		{
			name: "empty strategy collides like Default",
			args: args{
				strategy: "",
				in: map[string][]byte{
					"foo$bar%baz*bing": []byte(`noop`),
					"foo_bar_baz$bing": []byte(`noop`),
				},
			},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ConvertKeys(tt.args.strategy, tt.args.in)
			if (err != nil) != tt.wantErr {
				t.Errorf("ConvertKeys() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("ConvertKeys() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestTransformKeys(t *testing.T) {
	tests := []struct {
		name      string
		in        map[string][]byte
		transform func(string) string
		want      map[string][]byte
		wantErr   bool
	}{
		{
			name: "transforms keys and preserves values",
			in: map[string][]byte{
				"foo": []byte("bar"),
				"baz": []byte("qux"),
			},
			transform: func(key string) string {
				return key + "-transformed"
			},
			want: map[string][]byte{
				"foo-transformed": []byte("bar"),
				"baz-transformed": []byte("qux"),
			},
		},
		{
			name: "errors on transformed key collision",
			in: map[string][]byte{
				"foo": []byte("bar"),
				"baz": []byte("qux"),
			},
			transform: func(string) string {
				return "collision"
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := transformKeys(tt.in, tt.transform)
			if (err != nil) != tt.wantErr {
				t.Errorf("transformKeys() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("transformKeys() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestReverseKeys(t *testing.T) {
	type args struct {
		encodingStrategy esv1.ExternalSecretConversionStrategy
		decodingStrategy esv1alpha1.PushSecretConversionStrategy
		in               map[string][]byte
	}
	tests := []struct {
		name    string
		args    args
		want    map[string][]byte
		wantErr bool
	}{
		{
			name: "encoding and decoding strategy are selecting Unicode conversion and reverse unicode, so the in and want should match, this test covers Unicode characters beyond the Basic Multilingual Plane (BMP)",
			args: args{
				encodingStrategy: esv1.ExternalSecretConversionUnicode,
				decodingStrategy: esv1alpha1.PushSecretConversionReverseUnicode,
				in: map[string][]byte{
					keyWithEmojis: []byte(`noop`),
				},
			},
			want: map[string][]byte{
				keyWithEmojis: []byte(`noop`),
			},
		},
		{
			name: "encoding and decoding strategy are selecting Unicode conversion and reverse unicode, so the in and want should match, this test covers Unicode characters in the Basic Multilingual Plane (BMP)",
			args: args{
				encodingStrategy: esv1.ExternalSecretConversionUnicode,
				decodingStrategy: esv1alpha1.PushSecretConversionReverseUnicode,
				in: map[string][]byte{
					keyWithInvalidChars: []byte(`noop`),
				},
			},
			want: map[string][]byte{
				keyWithInvalidChars: []byte(`noop`),
			},
		},
		{
			name: "the encoding strategy is selecting Unicode conversion, but the decoding strategy is none, so we want an encoded representation of the content",
			args: args{
				encodingStrategy: esv1.ExternalSecretConversionUnicode,
				decodingStrategy: esv1alpha1.PushSecretConversionNone,
				in: map[string][]byte{
					keyWithInvalidChars: []byte(`noop`),
				},
			},
			want: map[string][]byte{
				keyWithEncodedInvalidChars: []byte(`noop`),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ConvertKeys(tt.args.encodingStrategy, tt.args.in)
			if (err != nil) != tt.wantErr {
				t.Errorf("ConvertKeys() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			got, err = ReverseKeys(tt.args.decodingStrategy, got)
			if (err != nil) != tt.wantErr {
				t.Errorf("ReverseKeys() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("ReverseKeys() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestNetworkValidate(t *testing.T) {
	tests := []struct {
		name    string
		network string
		address string
		host    string
	}{
		{name: "IPv4", network: "tcp4", address: "127.0.0.1:0"},
		{name: "DNS hostname", network: "tcp4", address: "127.0.0.1:0", host: "localhost"},
		{name: "IPv6", network: "tcp6", address: "[::1]:0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			listener, err := net.Listen(tt.network, tt.address)
			if err != nil {
				if tt.network == "tcp6" {
					t.Skipf("IPv6 loopback is unavailable: %v", err)
				}
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = listener.Close() })

			address := listener.Addr().String()
			if tt.host != "" {
				address = fmt.Sprintf("%s:%d", tt.host, listener.Addr().(*net.TCPAddr).Port)
			}
			assert.NoError(t, NetworkValidate("https://"+address, time.Second))
		})
	}
}

func TestNetworkValidateDefaultPort(t *testing.T) {
	for _, endpoint := range []string{"https://127.0.0.1", "https://localhost", "https://[::1]"} {
		t.Run(endpoint, func(t *testing.T) {
			err := NetworkValidate(endpoint, time.Second)
			if err == nil {
				return
			}

			// A listener on port 443 is not required, but the dial address must be valid.
			var opErr *net.OpError
			if !assert.ErrorAs(t, err, &opErr) {
				return
			}
			address, ok := opErr.Addr.(*net.TCPAddr)
			if assert.True(t, ok, "expected a TCP dial address") {
				assert.Equal(t, 443, address.Port)
			}
		})
	}
}

func TestRewrite(t *testing.T) {
	type args struct {
		operations []esv1.ExternalSecretRewrite
		in         map[string][]byte
	}
	tests := []struct {
		name    string
		args    args
		want    map[string][]byte
		wantErr bool
	}{
		{
			name: "using double merge",
			args: args{
				operations: []esv1.ExternalSecretRewrite{
					{
						Merge: &esv1.ExternalSecretRewriteMerge{
							Strategy:       esv1.ExternalSecretRewriteMergeStrategyJSON,
							ConflictPolicy: esv1.ExternalSecretRewriteMergeConflictPolicyIgnore,
							Into:           "merged",
							Priority:       []string{"a"},
						},
					},
					{
						Merge: &esv1.ExternalSecretRewriteMerge{
							Strategy:       esv1.ExternalSecretRewriteMergeStrategyExtract,
							ConflictPolicy: esv1.ExternalSecretRewriteMergeConflictPolicyIgnore,
							Priority:       []string{"b"},
						},
					},
				},
				in: map[string][]byte{
					"a": []byte(`{"host": "dba", "pass": "yola", "port": 123}`),
					"b": []byte(`{"host": "dbb", "pass": "yolb"}`),
				},
			},
			want: map[string][]byte{
				"host": []byte("dbb"),
				"pass": []byte("yolb"),
				"port": []byte("123"),
			},
		},
		{
			name: "using regexp and merge",
			args: args{
				operations: []esv1.ExternalSecretRewrite{
					{
						Regexp: &esv1.ExternalSecretRewriteRegexp{
							Source: "db/(.*)",
							Target: "$1",
						},
					},
					{
						Merge: &esv1.ExternalSecretRewriteMerge{
							Strategy:       esv1.ExternalSecretRewriteMergeStrategyJSON,
							ConflictPolicy: esv1.ExternalSecretRewriteMergeConflictPolicyIgnore,
							Into:           "merged",
							Priority:       []string{"a"},
						},
					},
				},
				in: map[string][]byte{
					"db/a": []byte(`{"host": "dba.example.com"}`),
					"db/b": []byte(`{"host": "dbb.example.com", "pass": "yolo"}`),
				},
			},
			want: map[string][]byte{
				"a":      []byte(`{"host": "dba.example.com"}`),
				"b":      []byte(`{"host": "dbb.example.com", "pass": "yolo"}`),
				"merged": []byte(`{"host":"dba.example.com","pass":"yolo"}`),
			},
		},
		{
			name: "replace of a single key",
			args: args{
				operations: []esv1.ExternalSecretRewrite{
					{
						Regexp: &esv1.ExternalSecretRewriteRegexp{
							Source: "-",
							Target: "_",
						},
					},
				},
				in: map[string][]byte{
					"foo-bar": []byte("bar"),
				},
			},
			want: map[string][]byte{
				"foo_bar": []byte("bar"),
			},
		},
		{
			name: "no operation",
			args: args{
				operations: []esv1.ExternalSecretRewrite{
					{
						Regexp: &esv1.ExternalSecretRewriteRegexp{
							Source: "hello",
							Target: "world",
						},
					},
				},
				in: map[string][]byte{
					"foo": []byte("bar"),
				},
			},
			want: map[string][]byte{
				"foo": []byte("bar"),
			},
		},
		{
			name: "removing prefix from keys",
			args: args{
				operations: []esv1.ExternalSecretRewrite{
					{
						Regexp: &esv1.ExternalSecretRewriteRegexp{
							Source: "^my/initial/path/",
							Target: "",
						},
					},
				},
				in: map[string][]byte{
					"my/initial/path/foo": []byte("bar"),
				},
			},
			want: map[string][]byte{
				"foo": []byte("bar"),
			},
		},
		{
			name: "using un-named capture groups",
			args: args{
				operations: []esv1.ExternalSecretRewrite{
					{
						Regexp: &esv1.ExternalSecretRewriteRegexp{
							Source: "f(.*)o",
							Target: "a_new_path_$1",
						},
					},
				},
				in: map[string][]byte{
					"foo":      []byte("bar"),
					"foodaloo": []byte("barr"),
				},
			},
			want: map[string][]byte{
				"a_new_path_o":      []byte("bar"),
				"a_new_path_oodalo": []byte("barr"),
			},
		},
		{
			name: "using named and numbered capture groups",
			args: args{
				operations: []esv1.ExternalSecretRewrite{
					{
						Regexp: &esv1.ExternalSecretRewriteRegexp{
							Source: "f(?P<content>.*)o",
							Target: "a_new_path_${content}_${1}",
						},
					},
				},
				in: map[string][]byte{
					"foo":  []byte("bar"),
					"floo": []byte("barr"),
				},
			},
			want: map[string][]byte{
				"a_new_path_o_o":   []byte("bar"),
				"a_new_path_lo_lo": []byte("barr"),
			},
		},
		{
			name: "using sequenced rewrite operations",
			args: args{
				operations: []esv1.ExternalSecretRewrite{
					{
						Regexp: &esv1.ExternalSecretRewriteRegexp{
							Source: "my/(.*?)/bar/(.*)",
							Target: "$1-$2",
						},
					},
					{
						Regexp: &esv1.ExternalSecretRewriteRegexp{
							Source: "-",
							Target: "_",
						},
					},
					{
						Regexp: &esv1.ExternalSecretRewriteRegexp{
							Source: "ass",
							Target: "***",
						},
					},
				},
				in: map[string][]byte{
					"my/app/bar/key":      []byte("bar"),
					"my/app/bar/password": []byte("barr"),
				},
			},
			want: map[string][]byte{
				"app_key":      []byte("bar"),
				"app_p***word": []byte("barr"),
			},
		},
		{
			name: "using transform rewrite operation to create env var format keys",
			args: args{
				operations: []esv1.ExternalSecretRewrite{
					{
						Regexp: &esv1.ExternalSecretRewriteRegexp{
							Source: "my/(.*?)/bar/(.*)",
							Target: "$1-$2",
						},
					},
					{
						Transform: &esv1.ExternalSecretRewriteTransform{
							Template: `{{ .value | upper | replace "-" "_" }}`,
						},
					},
				},
				in: map[string][]byte{
					"my/app/bar/key": []byte("bar"),
				},
			},
			want: map[string][]byte{
				"APP_KEY": []byte("bar"),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := RewriteMap(tt.args.operations, tt.args.in)
			if (err != nil) != tt.wantErr {
				t.Errorf("RewriteMap() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("RewriteMap() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRewriteTransformLimits(t *testing.T) {
	_, err := RewriteTransform(esv1.ExternalSecretRewriteTransform{Template: `{{ until 35000000 | join " " }}`}, map[string][]byte{"key": []byte("value")})
	assert.ErrorContains(t, err, "safety limit")
}

func TestRewriteBounds(t *testing.T) {
	// 24 rules that double a 1-byte key would build 2^24 bytes = 16 MiB.
	chain := make([]esv1.ExternalSecretRewrite, 24)
	for i := range chain {
		chain[i].Regexp = &esv1.ExternalSecretRewriteRegexp{Source: "^.*$", Target: "$0$0"}
	}
	_, err := RewriteMap(chain, map[string][]byte{"k": nil})
	assert.ErrorContains(t, err, "may exceed")

	// One rule: 100000 references x a 100-byte key would build 10 MB.
	_, err = RewriteRegexp(
		esv1.ExternalSecretRewriteRegexp{Source: "^.*$", Target: strings.Repeat("$0", 100000)},
		map[string][]byte{strings.Repeat("k", 100): nil},
	)
	assert.ErrorContains(t, err, "may exceed")

	// Ordinary keys, too many of them: 5000 keys x 250 bytes = 1250000 bytes > 1 MiB.
	many := make(map[string][]byte, 5000)
	for i := range 5000 {
		many[fmt.Sprintf("%0250d", i)] = nil
	}
	_, err = RewriteRegexp(esv1.ExternalSecretRewriteRegexp{Source: "^a", Target: "b"}, many)
	assert.ErrorContains(t, err, "may exceed")
	_, err = RewriteTransform(esv1.ExternalSecretRewriteTransform{Template: "{{ .value }}"}, many)
	assert.ErrorContains(t, err, "exceeds")
}

func TestReplaceKeyBoundedIsABound(t *testing.T) {
	for _, tt := range []struct{ source, target, key string }{
		{"x*", "-", "abc"},      // an empty match at every position
		{"x*", "$0$0", "xxaxx"}, // empty and non-empty matches
		{"(a)(b)", "$2$1$$", "ababab"},
		{"(?P<name>a+)", "${name}${name}", "aaaa"},
		{"a", "bbbb", "aaaa"},     // a target without "$"
		{".", "$0$0$0", "abcdef"}, // every byte matched and copied 3 times
		{"", "$", ""},             // a malformed reference on an empty key
	} {
		re := regexp.MustCompile(tt.source)
		want := re.ReplaceAllString(tt.key, tt.target)

		// A budget one byte short of the result must be refused: the bound is never below the result.
		budget := len(want) - 1
		_, err := ReplaceKeyBounded(re, tt.key, tt.target, &budget)
		assert.Error(t, err, "%q -> %q on %q", tt.source, tt.target, tt.key)

		budget = MaxRewrittenKeysBytes
		got, err := ReplaceKeyBounded(re, tt.key, tt.target, &budget)
		assert.NoError(t, err)
		assert.Equal(t, want, got)
		assert.Equal(t, MaxRewrittenKeysBytes-len(want), budget)
	}
}

func TestSelectMap(t *testing.T) {
	type args struct {
		operations []esv1.ExternalSecretSelect
		in         map[string][]byte
	}
	ptrStr := func(s string) *string { return &s }
	tests := []struct {
		name    string
		args    args
		want    map[string][]byte
		wantErr bool
	}{
		{
			name: "no operation",
			args: args{
				operations: nil,
				in: map[string][]byte{
					"foo": []byte("a"),
					"bar": []byte("b"),
				},
			},
			want: map[string][]byte{
				"foo": []byte("a"),
				"bar": []byte("b"),
			},
		},
		{
			name: "exclude by names",
			args: args{
				operations: []esv1.ExternalSecretSelect{
					{
						Regexp:    ptrStr(".*"),
						Operation: esv1.ExternalSecretSelectInclude,
					},
					{
						Names:     []string{"notesPlain", "username"},
						Operation: esv1.ExternalSecretSelectExclude,
					},
				},
				in: map[string][]byte{
					"password":   []byte("secret"),
					"notesPlain": []byte(""),
					"username":   []byte(""),
					"host":       []byte("db.example.com"),
				},
			},
			want: map[string][]byte{
				"password": []byte("secret"),
				"host":     []byte("db.example.com"),
			},
		},
		{
			name: "exclude by regexp",
			args: args{
				operations: []esv1.ExternalSecretSelect{
					{
						Regexp:    ptrStr("^db_"),
						Operation: esv1.ExternalSecretSelectExclude,
					},
				},
				in: map[string][]byte{
					"db_host":  []byte("localhost"),
					"db_port":  []byte("5432"),
					"app_name": []byte("myapp"),
				},
			},
			want: map[string][]byte{
				"app_name": []byte("myapp"),
			},
		},
		{
			name: "include by regexp",
			args: args{
				operations: []esv1.ExternalSecretSelect{
					{
						Regexp:    ptrStr("^db_"),
						Operation: esv1.ExternalSecretSelectInclude,
					},
				},
				in: map[string][]byte{
					"db_host":  []byte("localhost"),
					"db_port":  []byte("5432"),
					"app_name": []byte("myapp"),
				},
			},
			want: map[string][]byte{
				"db_host": []byte("localhost"),
				"db_port": []byte("5432"),
			},
		},
		{
			name: "using include then exclude",
			args: args{
				operations: []esv1.ExternalSecretSelect{
					{
						Regexp:    ptrStr(".*"),
						Operation: esv1.ExternalSecretSelectInclude,
					},
					{
						Regexp:    ptrStr("^notesPlain$"),
						Operation: esv1.ExternalSecretSelectExclude,
					},
				},
				in: map[string][]byte{
					"password":   []byte("secret"),
					"notesPlain": []byte(""),
					"host":       []byte("db.example.com"),
				},
			},
			want: map[string][]byte{
				"password": []byte("secret"),
				"host":     []byte("db.example.com"),
			},
		},
		{
			name: "include by names",
			args: args{
				operations: []esv1.ExternalSecretSelect{
					{
						Names:     []string{"host", "port"},
						Operation: esv1.ExternalSecretSelectInclude,
					},
				},
				in: map[string][]byte{
					"host":       []byte("localhost"),
					"port":       []byte("5432"),
					"notesPlain": []byte(""),
					"password":   []byte("secret"),
				},
			},
			want: map[string][]byte{
				"host": []byte("localhost"),
				"port": []byte("5432"),
			},
		},
		{
			name: "exclude nonexistent names",
			args: args{
				operations: []esv1.ExternalSecretSelect{
					{
						Names:     []string{"nonexistent"},
						Operation: esv1.ExternalSecretSelectExclude,
					},
				},
				in: map[string][]byte{
					"foo": []byte("a"),
					"bar": []byte("b"),
				},
			},
			want: map[string][]byte{
				"foo": []byte("a"),
				"bar": []byte("b"),
			},
		},
		{
			name: "invalid regexp",
			args: args{
				operations: []esv1.ExternalSecretSelect{
					{
						Regexp:    ptrStr("[invalid"),
						Operation: esv1.ExternalSecretSelectInclude,
					},
				},
				in: map[string][]byte{
					"foo": []byte("a"),
				},
			},
			wantErr: true,
		},
		{
			name: "defined but empty regexp matches all - exclude",
			args: args{
				operations: []esv1.ExternalSecretSelect{
					{
						Regexp:    ptrStr(""),
						Operation: esv1.ExternalSecretSelectExclude,
					},
				},
				in: map[string][]byte{
					"foo": []byte("a"),
					"bar": []byte("b"),
				},
			},
			want: map[string][]byte{},
		},
		{
			name: "defined but empty regexp matches all - include",
			args: args{
				operations: []esv1.ExternalSecretSelect{
					{
						Regexp:    ptrStr(""),
						Operation: esv1.ExternalSecretSelectInclude,
					},
				},
				in: map[string][]byte{
					"foo": []byte("a"),
					"bar": []byte("b"),
				},
			},
			want: map[string][]byte{
				"foo": []byte("a"),
				"bar": []byte("b"),
			},
		},
		{
			name: "empty input",
			args: args{
				operations: []esv1.ExternalSecretSelect{
					{
						Regexp:    ptrStr(".*"),
						Operation: esv1.ExternalSecretSelectInclude,
					},
				},
				in: map[string][]byte{},
			},
			want: map[string][]byte{},
		},
		{
			name: "using regexp and names together",
			args: args{
				operations: []esv1.ExternalSecretSelect{
					{
						Regexp:    ptrStr("^db_"),
						Names:     []string{"app_name"},
						Operation: esv1.ExternalSecretSelectInclude,
					},
				},
				in: map[string][]byte{
					"db_host":  []byte("localhost"),
					"db_port":  []byte("5432"),
					"app_name": []byte("myapp"),
					"other":    []byte("value"),
				},
			},
			want: map[string][]byte{
				"db_host":  []byte("localhost"),
				"db_port":  []byte("5432"),
				"app_name": []byte("myapp"),
			},
		},
		{
			name: "unknown operation",
			args: args{
				operations: []esv1.ExternalSecretSelect{
					{
						Names:     []string{"foo"},
						Operation: esv1.ExternalSecretSelectOperation("Unknown"),
					},
				},
				in: map[string][]byte{
					"foo": []byte("a"),
				},
			},
			wantErr: true,
		},
		{
			name: "exclude by name then include all - sequential additive",
			args: args{
				operations: []esv1.ExternalSecretSelect{
					{
						Names:     []string{"host"},
						Operation: esv1.ExternalSecretSelectExclude,
					},
					{
						Regexp:    ptrStr(".*"),
						Operation: esv1.ExternalSecretSelectInclude,
					},
				},
				in: map[string][]byte{
					"host":     []byte("localhost"),
					"port":     []byte("5432"),
					"password": []byte("secret"),
				},
			},
			want: map[string][]byte{
				"port":     []byte("5432"),
				"password": []byte("secret"),
			},
		},
		{
			name: "exclude by regexp then include all - sequential additive",
			args: args{
				operations: []esv1.ExternalSecretSelect{
					{
						Regexp:    ptrStr("^host$"),
						Operation: esv1.ExternalSecretSelectExclude,
					},
					{
						Regexp:    ptrStr(".*"),
						Operation: esv1.ExternalSecretSelectInclude,
					},
				},
				in: map[string][]byte{
					"host":     []byte("localhost"),
					"port":     []byte("5432"),
					"password": []byte("secret"),
				},
			},
			want: map[string][]byte{
				"port":     []byte("5432"),
				"password": []byte("secret"),
			},
		},
		{
			name: "exclude all then include all - results in zero keys",
			args: args{
				operations: []esv1.ExternalSecretSelect{
					{
						Regexp:    ptrStr(".*"),
						Operation: esv1.ExternalSecretSelectExclude,
					},
					{
						Regexp:    ptrStr(".*"),
						Operation: esv1.ExternalSecretSelectInclude,
					},
				},
				in: map[string][]byte{
					"foo": []byte("a"),
					"bar": []byte("b"),
				},
			},
			want: map[string][]byte{},
		},
		{
			name: "include all then exclude all - results in zero keys",
			args: args{
				operations: []esv1.ExternalSecretSelect{
					{
						Regexp:    ptrStr(".*"),
						Operation: esv1.ExternalSecretSelectInclude,
					},
					{
						Regexp:    ptrStr(".*"),
						Operation: esv1.ExternalSecretSelectExclude,
					},
				},
				in: map[string][]byte{
					"foo": []byte("a"),
					"bar": []byte("b"),
				},
			},
			want: map[string][]byte{},
		},
		{
			name: "exclude prefix then include subset - only subset remains",
			args: args{
				operations: []esv1.ExternalSecretSelect{
					{
						Regexp:    ptrStr("^foo-"),
						Operation: esv1.ExternalSecretSelectExclude,
					},
					{
						Regexp:    ptrStr("^bar-"),
						Operation: esv1.ExternalSecretSelectInclude,
					},
				},
				in: map[string][]byte{
					"foo-one": []byte("1"),
					"foo-two": []byte("2"),
					"bar-one": []byte("3"),
					"bar-two": []byte("4"),
					"baz-one": []byte("5"),
				},
			},
			want: map[string][]byte{
				"bar-one": []byte("3"),
				"bar-two": []byte("4"),
			},
		},
		{
			name: "include subset then exclude specific - narrowing down",
			args: args{
				operations: []esv1.ExternalSecretSelect{
					{
						Regexp:    ptrStr("^db_"),
						Operation: esv1.ExternalSecretSelectInclude,
					},
					{
						Names:     []string{"db_password"},
						Operation: esv1.ExternalSecretSelectExclude,
					},
				},
				in: map[string][]byte{
					"db_host":     []byte("localhost"),
					"db_port":     []byte("5432"),
					"db_password": []byte("secret"),
					"app_name":    []byte("myapp"),
				},
			},
			want: map[string][]byte{
				"db_host": []byte("localhost"),
				"db_port": []byte("5432"),
			},
		},
		{
			name: "exclude set then include all and include a specific subset",
			args: args{
				operations: []esv1.ExternalSecretSelect{
					{
						Regexp:    ptrStr("^foo_"),
						Operation: esv1.ExternalSecretSelectExclude,
					},
					{
						Regexp:    ptrStr(".*"),
						Operation: esv1.ExternalSecretSelectInclude,
					},
					{
						Regexp:    ptrStr("^bar_special_ones_"),
						Operation: esv1.ExternalSecretSelectInclude,
					},
				},
				in: map[string][]byte{
					"foo_1":               []byte("drop"),
					"foo_2":               []byte("drop"),
					"foo_bar":             []byte("drop"),
					"bar_1":               []byte("drop"),
					"bar_2":               []byte("drop"),
					"bar_ordinary_ones_1": []byte("drop"),
					"bar_special_ones_1":  []byte("keep"),
					"bar_special_ones_2":  []byte("keep"),
				},
			},
			want: map[string][]byte{
				"bar_special_ones_1": []byte("keep"),
				"bar_special_ones_2": []byte("keep"),
			},
		},
		{
			name: "multi-step narrowing specific regex and names",
			args: args{
				operations: []esv1.ExternalSecretSelect{
					{
						Regexp:    ptrStr("^(api|db|cache)_"),
						Operation: esv1.ExternalSecretSelectInclude,
					},
					{
						Names:     []string{"api_key", "db_password"},
						Operation: esv1.ExternalSecretSelectExclude,
					},
					{
						Regexp:    ptrStr("^cache_ttl"),
						Operation: esv1.ExternalSecretSelectExclude,
					},
					{
						Regexp:    ptrStr("^(db|cache)_"),
						Operation: esv1.ExternalSecretSelectInclude,
					},
				},
				in: map[string][]byte{
					"api_host":    []byte("api.example.com"),
					"api_key":     []byte("secret-key"),
					"api_port":    []byte("443"),
					"db_host":     []byte("db.example.com"),
					"db_port":     []byte("5432"),
					"db_password": []byte("secret"),
					"cache_host":  []byte("redis.example.com"),
					"cache_ttl":   []byte("300"),
					"cache_port":  []byte("6379"),
					"app_name":    []byte("myapp"),
					"log_level":   []byte("info"),
				},
			},
			want: map[string][]byte{
				"db_host":    []byte("db.example.com"),
				"db_port":    []byte("5432"),
				"cache_host": []byte("redis.example.com"),
				"cache_port": []byte("6379"),
			},
		},
		{
			name: "interleaved includes and excludes with overlap of regex and names",
			args: args{
				operations: []esv1.ExternalSecretSelect{
					{
						Regexp:    ptrStr("^env_"),
						Names:     []string{"version", "region"},
						Operation: esv1.ExternalSecretSelectInclude,
					},
					{
						Regexp:    ptrStr("_secret$"),
						Names:     []string{"env_debug"},
						Operation: esv1.ExternalSecretSelectExclude,
					},
					{
						Regexp:    ptrStr("^env_prod"),
						Operation: esv1.ExternalSecretSelectInclude,
					},
					{
						Names:     []string{"env_prod_cache"},
						Operation: esv1.ExternalSecretSelectExclude,
					},
				},
				in: map[string][]byte{
					"env_prod_host":    []byte("keep.example.com"),
					"env_prod_port":    []byte("443-keep"),
					"env_prod_secret":  []byte("drop"),
					"env_prod_cache":   []byte("redis://drop"),
					"env_staging_host": []byte("drop.example.com"),
					"env_debug":        []byte("drop"),
					"version":          []byte("drop-v1.2.0"),
					"region":           []byte("dropped-region"),
					"unrelated":        []byte("noise"),
				},
			},
			want: map[string][]byte{
				"env_prod_host": []byte("keep.example.com"),
				"env_prod_port": []byte("443-keep"),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := SelectMap(tt.args.operations, tt.args.in)
			if (err != nil) != tt.wantErr {
				t.Errorf("SelectMap() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("SelectMap() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRewriteMerge(t *testing.T) {
	type args struct {
		operation esv1.ExternalSecretRewriteMerge
		in        map[string][]byte
	}
	tests := []struct {
		name    string
		args    args
		want    map[string][]byte
		wantErr bool
	}{
		{
			name: "using empty merge",
			args: args{
				operation: esv1.ExternalSecretRewriteMerge{},
				in: map[string][]byte{
					"mongo-credentials": []byte(`{"username": "foz", "password": "baz"}`),
					"redis-credentials": []byte(`{"host": "redis.example.com", "port": "6379"}`),
				},
			},
			want: map[string][]byte{
				"username": []byte("foz"),
				"password": []byte("baz"),
				"host":     []byte("redis.example.com"),
				"port":     []byte("6379"),
			},
			wantErr: false,
		},
		{
			name: "using priority",
			args: args{
				operation: esv1.ExternalSecretRewriteMerge{
					ConflictPolicy: esv1.ExternalSecretRewriteMergeConflictPolicyIgnore,
					Priority:       []string{"mongo-credentials", "redis-credentials"},
				},
				in: map[string][]byte{
					"redis-credentials": []byte(`{"host": "redis.example.com", "port": "6379"}`),
					"mongo-credentials": []byte(`{"username": "foz", "password": "baz"}`),
					"other-credentials": []byte(`{"key": "value", "host": "other.example.com"}`),
				},
			},
			want: map[string][]byte{
				"username": []byte("foz"),
				"password": []byte("baz"),
				"host":     []byte("redis.example.com"),
				"port":     []byte("6379"),
				"key":      []byte("value"),
			},
			wantErr: false,
		},
		{
			name: "using priority with keys not in input (default strict)",
			args: args{
				operation: esv1.ExternalSecretRewriteMerge{
					ConflictPolicy: esv1.ExternalSecretRewriteMergeConflictPolicyIgnore,
					Priority:       []string{"non-existent-key", "another-missing-key", "mongo-credentials"},
				},
				in: map[string][]byte{
					"mongo-credentials": []byte(`{"username": "foz", "password": "baz"}`),
					"redis-credentials": []byte(`{"host": "redis.example.com", "port": "6379"}`),
				},
			},
			want:    nil,
			wantErr: true,
		},
		{
			name: "using priority with keys not in input and ignore policy",
			args: args{
				operation: esv1.ExternalSecretRewriteMerge{
					ConflictPolicy: esv1.ExternalSecretRewriteMergeConflictPolicyIgnore,
					Priority:       []string{"non-existent-key", "mongo-credentials"},
					PriorityPolicy: esv1.ExternalSecretRewriteMergePriorityPolicyIgnoreNotFound,
				},
				in: map[string][]byte{
					"mongo-credentials": []byte(`{"username": "foz", "password": "baz"}`),
					"redis-credentials": []byte(`{"host": "redis.example.com", "port": "6379"}`),
				},
			},
			want: map[string][]byte{
				"username": []byte("foz"),
				"password": []byte("baz"),
				"host":     []byte("redis.example.com"),
				"port":     []byte("6379"),
			},
			wantErr: false,
		},
		{
			name: "using conflict policy error",
			args: args{
				operation: esv1.ExternalSecretRewriteMerge{
					ConflictPolicy: esv1.ExternalSecretRewriteMergeConflictPolicyError,
				},
				in: map[string][]byte{
					"mongo-credentials": []byte(`{"username": "foz", "password": "baz"}`),
					"redis-credentials": []byte(`{"username": "redis", "port": "6379"}`),
				},
			},
			want:    nil,
			wantErr: true,
		},
		{
			name: "using JSON strategy",
			args: args{
				operation: esv1.ExternalSecretRewriteMerge{
					Strategy: esv1.ExternalSecretRewriteMergeStrategyJSON,
					Into:     "credentials",
				},
				in: map[string][]byte{
					"mongo-credentials": []byte(`{"username": "foz", "password": "baz"}`),
					"redis-credentials": []byte(`{"host": "redis.example.com", "port": "6379"}`),
				},
			},
			want: map[string][]byte{
				"mongo-credentials": []byte(`{"username": "foz", "password": "baz"}`),
				"redis-credentials": []byte(`{"host": "redis.example.com", "port": "6379"}`),
				"credentials": func() []byte {
					expected := map[string]any{
						"username": "foz",
						"password": "baz",
						"host":     "redis.example.com",
						"port":     "6379",
					}
					b, _ := json.Marshal(expected)
					return b
				}(),
			},
			wantErr: false,
		},
		{
			name: "using JSON strategy without into",
			args: args{
				operation: esv1.ExternalSecretRewriteMerge{
					Strategy: esv1.ExternalSecretRewriteMergeStrategyJSON,
				},
				in: map[string][]byte{
					"mongo-credentials": []byte(`{"username": "foz", "password": "baz"}`),
					"redis-credentials": []byte(`{"host": "redis.example.com", "port": "6379"}`),
				},
			},
			want:    nil,
			wantErr: true,
		},
		{
			name: "with invalid JSON",
			args: args{
				operation: esv1.ExternalSecretRewriteMerge{},
				in: map[string][]byte{
					"invalid-json": []byte(`{"username": "foz", "password": "baz"`),
				},
			},
			want:    nil,
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := RewriteMerge(tt.args.operation, tt.args.in)
			if (err != nil) != tt.wantErr {
				t.Errorf("RewriteMerge() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("RewriteMerge() = %v, want %v", got, tt.want)
			}
		})
	}
}
func TestReverse(t *testing.T) {
	type args struct {
		strategy esv1alpha1.PushSecretConversionStrategy
		in       string
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "do not change the key when using the None strategy",
			args: args{
				strategy: esv1alpha1.PushSecretConversionNone,
				in:       keyWithEncodedInvalidChars,
			},
			want: keyWithEncodedInvalidChars,
		},
		{
			name: "reverse an unicode encoded key",
			args: args{
				strategy: esv1alpha1.PushSecretConversionReverseUnicode,
				in:       keyWithEncodedInvalidChars,
			},
			want: keyWithInvalidChars,
		},
		{
			name: "do not attempt to decode an invalid unicode representation",
			args: args{
				strategy: esv1alpha1.PushSecretConversionReverseUnicode,
				in:       "_U0xxx_x_U005b_",
			},
			want: "_U0xxx_x[",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := reverse(tt.args.strategy, tt.args.in); got != tt.want {
				t.Errorf("reverse() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFetchValueFromMetadata(t *testing.T) {
	type args struct {
		key  string
		data *apiextensionsv1.JSON
		def  any
	}
	type testCase struct {
		name    string
		args    args
		wantT   any
		wantErr bool
	}
	tests := []testCase{
		{
			name: "plain dig for an existing key",
			args: args{
				key: "key",
				data: &apiextensionsv1.JSON{
					Raw: []byte(
						`{"key": "value"}`,
					),
				},
				def: "def",
			},
			wantT:   "value",
			wantErr: false,
		},
		{
			name: "return default if key not found",
			args: args{
				key: "key2",
				data: &apiextensionsv1.JSON{
					Raw: []byte(
						`{"key": "value"}`,
					),
				},
				def: "def",
			},
			wantT:   "def",
			wantErr: false,
		},
		{
			name: "use a different type",
			args: args{
				key: "key",
				data: &apiextensionsv1.JSON{
					Raw: []byte(
						`{"key": 123}`,
					),
				},
				def: 1234,
			},
			wantT:   float64(123), // unmarshal is always float64
			wantErr: false,
		},
		{
			name: "digging deeper",
			args: args{
				key: "key2",
				data: &apiextensionsv1.JSON{
					Raw: []byte(
						`{"key": {"key2": "value"}}`,
					),
				},
				def: "",
			},
			wantT:   "value",
			wantErr: false,
		},
		{
			name: "digging for a slice",
			args: args{
				key: "topics",
				data: &apiextensionsv1.JSON{
					Raw: []byte(
						`{"topics": ["topic1", "topic2"]}`,
					),
				},
				def: []string{},
			},
			wantT:   []any{"topic1", "topic2"}, // we don't have deep type matching so it's not an []string{} but []any.
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotT, err := FetchValueFromMetadata(tt.args.key, tt.args.data, tt.args.def)
			if (err != nil) != tt.wantErr {
				t.Errorf("FetchValueFromMetadata() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			assert.Equal(t, tt.wantT, gotT)
		})
	}
}

func TestJSONToSecretDataMap(t *testing.T) {
	t.Run("string values", func(t *testing.T) {
		got, err := JSONToSecretDataMap([]byte(`{"foo":"bar"}`))
		assert.NoError(t, err)
		assert.Equal(t, map[string][]byte{"foo": []byte("bar")}, got)
	})

	t.Run("nested and non-string values", func(t *testing.T) {
		got, err := JSONToSecretDataMap([]byte(`{"username":"my_user","port":5432,"nested":{"baz":"nestedval"}}`))
		assert.NoError(t, err)
		assert.Equal(t, map[string][]byte{
			"username": []byte("my_user"),
			"port":     []byte("5432"),
			"nested":   []byte(`{"baz":"nestedval"}`),
		}, got)
	})

	t.Run("null value", func(t *testing.T) {
		got, err := JSONToSecretDataMap([]byte(`{"key":null}`))
		assert.NoError(t, err)
		assert.Equal(t, map[string][]byte{"key": []byte("")}, got)
	})

	t.Run("invalid json", func(t *testing.T) {
		_, err := JSONToSecretDataMap([]byte(`not-json`))
		assert.Error(t, err)
	})
}

func TestGetByteValue(t *testing.T) {
	type args struct {
		data any
	}
	type testCase struct {
		name    string
		args    args
		want    []byte
		wantErr bool
	}
	tests := []testCase{
		{
			name: "string",
			args: args{
				data: "value",
			},
			want:    []byte("value"),
			wantErr: false,
		},
		{
			name: "map of any",
			args: args{
				data: map[string]any{
					"key": "value",
				},
			},
			want:    []byte(`{"key":"value"}`),
			wantErr: false,
		},
		{
			name: "slice of string",
			args: args{
				data: []string{"value1", "value2"},
			},
			want:    []byte("value1\nvalue2"),
			wantErr: false,
		},
		{
			name: "json.RawMessage",
			args: args{
				data: json.RawMessage(`{"key":"value"}`),
			},
			want:    []byte(`{"key":"value"}`),
			wantErr: false,
		},
		{
			name: "float64",
			args: args{
				data: 123.45,
			},
			want:    []byte("123.45"),
			wantErr: false,
		},
		{
			name: "json.Number",
			args: args{
				data: json.Number("123.45"),
			},
			want:    []byte("123.45"),
			wantErr: false,
		},
		{
			name: "slice of any",
			args: args{
				data: []any{"value1", "value2"},
			},
			want:    []byte(`["value1","value2"]`),
			wantErr: false,
		},
		{
			name: "boolean",
			args: args{
				data: true,
			},
			want:    []byte("true"),
			wantErr: false,
		},
		{
			name: "nil",
			args: args{
				data: nil,
			},
			want:    []byte(nil),
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := GetByteValue(tt.args.data)
			if (err != nil) != tt.wantErr {
				t.Errorf("GetByteValue() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("GetByteValue() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCompareStringAndByteSlices(t *testing.T) {
	type args struct {
		stringValue    *string
		byteValueSlice []byte
	}
	type testCase struct {
		name    string
		args    args
		want    bool
		wantErr bool
	}
	tests := []testCase{
		{
			name: "same contents",
			args: args{
				stringValue:    new("value"),
				byteValueSlice: []byte("value"),
			},
			want:    true,
			wantErr: true,
		}, {
			name: "different contents",
			args: args{
				stringValue:    new("value89"),
				byteValueSlice: []byte("value"),
			},
			want:    true,
			wantErr: false,
		}, {
			name: "same contents with random",
			args: args{
				stringValue:    new("value89!3#@212"),
				byteValueSlice: []byte("value89!3#@212"),
			},
			want:    true,
			wantErr: true,
		}, {
			name: "check Nil",
			args: args{
				stringValue:    nil,
				byteValueSlice: []byte("value89!3#@212"),
			},
			want:    false,
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := CompareStringAndByteSlices(tt.args.stringValue, tt.args.byteValueSlice)
			if got != tt.wantErr {
				t.Errorf("CompareStringAndByteSlices() got = %v, want = %v", got, tt.wantErr)
				return
			}
		})
	}
}

func TestValidateSecretSelector(t *testing.T) {
	tests := []struct {
		desc     string
		store    esv1.GenericStore
		ref      esmetav1.SecretKeySelector
		expected error
	}{
		{
			desc: "cluster secret store with namespace reference",
			store: &esv1.ClusterSecretStore{
				Kind: esv1.ClusterSecretStoreKind,
			},
			ref: esmetav1.SecretKeySelector{
				Namespace: new("test"),
			},
			expected: nil,
		},
		{
			desc: "secret store without namespace reference",
			store: &esv1.SecretStore{
				Kind: esv1.SecretStoreKind,
			},
			ref:      esmetav1.SecretKeySelector{},
			expected: nil,
		},
		{
			desc: "secret store with the same namespace reference",
			store: &esv1.SecretStore{
				Kind:      esv1.SecretStoreKind,
				Namespace: "test",
			},
			ref: esmetav1.SecretKeySelector{
				Namespace: new("test"),
			},
			expected: nil,
		},
		{
			desc: "cluster secret store without namespace reference",
			store: &esv1.ClusterSecretStore{
				Kind: esv1.ClusterSecretStoreKind,
			},
			ref:      esmetav1.SecretKeySelector{},
			expected: errRequireNamespace,
		},
		{
			desc: "secret store with the different namespace reference",
			store: &esv1.SecretStore{
				Kind:      esv1.SecretStoreKind,
				Namespace: "test",
			},
			ref: esmetav1.SecretKeySelector{
				Namespace: new("different"),
			},
			expected: errNamespaceNotAllowed,
		},
	}

	for _, tt := range tests {
		t.Run(tt.desc, func(t *testing.T) {
			got := ValidateSecretSelector(tt.store, tt.ref)
			if !errors.Is(got, tt.expected) {
				t.Errorf("ValidateSecretSelector() got = %v, want = %v", got, tt.expected)
				return
			}
		})
	}
}

func TestValidateReferentSecretSelector(t *testing.T) {
	tests := []struct {
		desc     string
		store    esv1.GenericStore
		ref      esmetav1.SecretKeySelector
		expected error
	}{
		{
			desc: "cluster secret store with namespace reference",
			store: &esv1.ClusterSecretStore{
				Kind: esv1.ClusterSecretStoreKind,
			},
			ref: esmetav1.SecretKeySelector{
				Namespace: new("test"),
			},
			expected: nil,
		},
		{
			desc: "secret store without namespace reference",
			store: &esv1.SecretStore{
				Kind: esv1.SecretStoreKind,
			},
			ref:      esmetav1.SecretKeySelector{},
			expected: nil,
		},
		{
			desc: "secret store with the same namespace reference",
			store: &esv1.SecretStore{
				Kind:      esv1.SecretStoreKind,
				Namespace: "test",
			},
			ref: esmetav1.SecretKeySelector{
				Namespace: new("test"),
			},
			expected: nil,
		},
		{
			desc: "secret store with the different namespace reference",
			store: &esv1.SecretStore{
				Kind:      esv1.SecretStoreKind,
				Namespace: "test",
			},
			ref: esmetav1.SecretKeySelector{
				Namespace: new("different"),
			},
			expected: errNamespaceNotAllowed,
		},
	}

	for _, tt := range tests {
		t.Run(tt.desc, func(t *testing.T) {
			got := ValidateReferentSecretSelector(tt.store, tt.ref)
			if !errors.Is(got, tt.expected) {
				t.Errorf("ValidateReferentSecretSelector() got = %v, want = %v", got, tt.expected)
				return
			}
		})
	}
}

func TestValidateServiceAccountSelector(t *testing.T) {
	tests := []struct {
		desc     string
		store    esv1.GenericStore
		ref      esmetav1.ServiceAccountSelector
		expected error
	}{
		{
			desc: "cluster secret store with namespace reference",
			store: &esv1.ClusterSecretStore{
				Kind: esv1.ClusterSecretStoreKind,
			},
			ref: esmetav1.ServiceAccountSelector{
				Namespace: new("test"),
			},
			expected: nil,
		},
		{
			desc: "secret store without namespace reference",
			store: &esv1.SecretStore{
				Kind: esv1.SecretStoreKind,
			},
			ref:      esmetav1.ServiceAccountSelector{},
			expected: nil,
		},
		{
			desc: "secret store with the same namespace reference",
			store: &esv1.SecretStore{
				Kind:      esv1.SecretStoreKind,
				Namespace: "test",
			},
			ref: esmetav1.ServiceAccountSelector{
				Namespace: new("test"),
			},
			expected: nil,
		},
		{
			desc: "cluster secret store without namespace reference",
			store: &esv1.ClusterSecretStore{
				Kind: esv1.ClusterSecretStoreKind,
			},
			ref:      esmetav1.ServiceAccountSelector{},
			expected: errRequireNamespace,
		},
		{
			desc: "secret store with the different namespace reference",
			store: &esv1.SecretStore{
				Kind:      esv1.SecretStoreKind,
				Namespace: "test",
			},
			ref: esmetav1.ServiceAccountSelector{
				Namespace: new("different"),
			},
			expected: errNamespaceNotAllowed,
		},
	}

	for _, tt := range tests {
		t.Run(tt.desc, func(t *testing.T) {
			got := ValidateServiceAccountSelector(tt.store, tt.ref)
			if !errors.Is(got, tt.expected) {
				t.Errorf("ValidateServiceAccountSelector() got = %v, want = %v", got, tt.expected)
				return
			}
		})
	}
}

func TestValidateReferentServiceAccountSelector(t *testing.T) {
	tests := []struct {
		desc     string
		store    esv1.GenericStore
		ref      esmetav1.ServiceAccountSelector
		expected error
	}{
		{
			desc: "cluster secret store with namespace reference",
			store: &esv1.ClusterSecretStore{
				Kind: esv1.ClusterSecretStoreKind,
			},
			ref: esmetav1.ServiceAccountSelector{
				Namespace: new("test"),
			},
			expected: nil,
		},
		{
			desc: "secret store without namespace reference",
			store: &esv1.SecretStore{
				Kind: esv1.SecretStoreKind,
			},
			ref:      esmetav1.ServiceAccountSelector{},
			expected: nil,
		},
		{
			desc: "secret store with the same namespace reference",
			store: &esv1.SecretStore{
				Kind:      esv1.SecretStoreKind,
				Namespace: "test",
			},
			ref: esmetav1.ServiceAccountSelector{
				Namespace: new("test"),
			},
			expected: nil,
		},
		{
			desc: "secret store with the different namespace reference",
			store: &esv1.SecretStore{
				Kind:      esv1.SecretStoreKind,
				Namespace: "test",
			},
			ref: esmetav1.ServiceAccountSelector{
				Namespace: new("different"),
			},
			expected: errNamespaceNotAllowed,
		},
	}

	for _, tt := range tests {
		t.Run(tt.desc, func(t *testing.T) {
			got := ValidateReferentServiceAccountSelector(tt.store, tt.ref)
			if !errors.Is(got, tt.expected) {
				t.Errorf("ValidateReferentServiceAccountSelector() got = %v, want = %v", got, tt.expected)
				return
			}
		})
	}
}

func TestFetchCACertFromSourceRejectsCrossNamespaceCAProviderConfigMapForSecretStore(t *testing.T) {
	fakeClient := clientfake.NewClientBuilder().WithObjects(
		&v1.ConfigMap{
			Name:      "ca-cm",
			Namespace: "default",
			Data: map[string]string{
				"ca.crt": "local-cert",
			},
		},
		&v1.ConfigMap{
			Name:      "ca-cm",
			Namespace: "other",
			Data: map[string]string{
				"ca.crt": "other-cert",
			},
		},
	).Build()

	cert, err := FetchCACertFromSource(context.Background(), CreateCertOpts{
		CAProvider: &esv1.CAProvider{
			Type:      esv1.CAProviderTypeConfigMap,
			Name:      "ca-cm",
			Key:       "ca.crt",
			Namespace: new("other"),
		},
		StoreKind: esv1.SecretStoreKind,
		Namespace: "default",
		Client:    fakeClient,
	})

	assert.ErrorIs(t, err, errNamespaceNotAllowed)
	assert.Nil(t, cert)
}

func TestFetchCACertFromSourceRejectsCrossNamespaceCAProviderSecretForSecretStore(t *testing.T) {
	fakeClient := clientfake.NewClientBuilder().WithObjects(
		&v1.Secret{
			Name:      "ca-secret",
			Namespace: "default",
			Data: map[string][]byte{
				"tls.crt": []byte("local-cert"),
			},
		},
		&v1.Secret{
			Name:      "ca-secret",
			Namespace: "other",
			Data: map[string][]byte{
				"tls.crt": []byte("other-cert"),
			},
		},
	).Build()

	cert, err := FetchCACertFromSource(context.Background(), CreateCertOpts{
		CAProvider: &esv1.CAProvider{
			Type:      esv1.CAProviderTypeSecret,
			Name:      "ca-secret",
			Key:       "tls.crt",
			Namespace: new("other"),
		},
		StoreKind: esv1.SecretStoreKind,
		Namespace: "default",
		Client:    fakeClient,
	})

	assert.ErrorIs(t, err, errNamespaceNotAllowed)
	assert.Nil(t, cert)
}

const mockJWTToken = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIiwibmFtZSI6IkpvaG4gRG9lIiwiZXhwIjoxNzAwMDAwMDAwfQ.signature"

func TestParseJWTClaims(t *testing.T) {
	// Mock JWT token with known payload
	mockToken := mockJWTToken

	claims, err := ParseJWTClaims(mockToken)
	if err != nil {
		t.Fatalf("Failed to get claims: %v", err)
	}

	if claims["sub"] != "1234567890" {
		t.Errorf("Expected sub claim to be '1234567890', got %v", claims["sub"])
	}
	if claims["name"] != "John Doe" {
		t.Errorf("Expected name claim to be 'John Doe', got %v", claims["name"])
	}
}

func TestExtractJWTExpiration(t *testing.T) {
	// Mock JWT token with known exp claim
	mockToken := mockJWTToken

	exp, err := ExtractJWTExpiration(mockToken)
	if err != nil {
		t.Fatalf("Failed to get token expiration: %v", err)
	}

	if exp != "1700000000" {
		t.Errorf("Expected expiration to be '1700000000', got %s", exp)
	}
}
