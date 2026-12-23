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
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// fromProperties parses a Java .properties formatted string into a map[string]any.
func fromProperties(input string) (map[string]any, error) {
	result := make(map[string]any)
	input = strings.TrimPrefix(input, "\uFEFF")

	pos := 0
	for pos < len(input) {
		line, nextPos, ok := nextPhysicalLine(input, pos)
		pos = nextPos
		if !ok {
			break
		}

		trimmed := trimLeadingPropSpace(line)
		if trimmed == "" || trimmed[0] == '#' || trimmed[0] == '!' {
			continue
		}

		var logical strings.Builder
		cur := trimmed
		for {
			if !hasOddTrailingBackslashes(cur) {
				logical.WriteString(cur)
				break
			}
			logical.WriteString(cur[:len(cur)-1])
			nextLine, np, hasMore := nextPhysicalLine(input, pos)
			pos = np
			if !hasMore {
				break
			}
			cur = trimLeadingPropSpace(nextLine)
		}

		key, val, err := parsePropertyLine(logical.String())
		if err != nil {
			return nil, err
		}
		result[key] = val
	}

	return result, nil
}

func nextPhysicalLine(s string, pos int) (line string, nextPos int, ok bool) {
	if pos >= len(s) {
		return "", pos, false
	}
	end := pos
	for end < len(s) && s[end] != '\n' && s[end] != '\r' {
		end++
	}
	line = s[pos:end]
	if end < len(s) {
		if s[end] == '\r' && end+1 < len(s) && s[end+1] == '\n' {
			end += 2
		} else {
			end++
		}
	}
	return line, end, true
}

func isPropSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\f'
}

func trimLeadingPropSpace(s string) string {
	i := 0
	for i < len(s) && isPropSpace(s[i]) {
		i++
	}
	return s[i:]
}

func hasOddTrailingBackslashes(s string) bool {
	count := 0
	for i := len(s) - 1; i >= 0 && s[i] == '\\'; i-- {
		count++
	}
	return count%2 == 1
}

func parsePropertyLine(line string) (string, string, error) {
	var keyBuf strings.Builder
	i := 0
	for i < len(line) {
		b := line[i]
		if b == '=' || b == ':' || isPropSpace(b) {
			break
		}
		r, nextIdx, err := decodePropChar(line, i)
		if err != nil {
			return "", "", err
		}
		keyBuf.WriteRune(r)
		i = nextIdx
	}

	for i < len(line) && isPropSpace(line[i]) {
		i++
	}
	if i < len(line) && (line[i] == '=' || line[i] == ':') {
		i++
		for i < len(line) && isPropSpace(line[i]) {
			i++
		}
	}

	var valBuf strings.Builder
	for i < len(line) {
		r, nextIdx, err := decodePropChar(line, i)
		if err != nil {
			return "", "", err
		}
		valBuf.WriteRune(r)
		i = nextIdx
	}

	return keyBuf.String(), valBuf.String(), nil
}

func decodePropChar(s string, i int) (rune, int, error) {
	if s[i] != '\\' {
		r, size := utf8.DecodeRuneInString(s[i:])
		return r, i + size, nil
	}
	if i+1 >= len(s) {
		return '\\', i + 1, nil
	}
	switch s[i+1] {
	case 't':
		return '\t', i + 2, nil
	case 'n':
		return '\n', i + 2, nil
	case 'r':
		return '\r', i + 2, nil
	case 'f':
		return '\f', i + 2, nil
	case 'u':
		if i+6 > len(s) {
			return 0, 0, fmt.Errorf("invalid unicode escape %q in properties", s[i:])
		}
		code, err := strconv.ParseUint(s[i+2:i+6], 16, 16)
		if err != nil {
			return 0, 0, fmt.Errorf("invalid unicode escape %q in properties: %w", s[i:i+6], err)
		}
		return rune(code), i + 6, nil
	default:
		r, size := utf8.DecodeRuneInString(s[i+1:])
		return r, i + 1 + size, nil
	}
}
