// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package matcher

import (
	"errors"
	"fmt"
	"regexp"
	"regexp/syntax"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ErrUnsupportedRE2Syntax reports that a pattern is valid upstream non-ICU RE2
// syntax but uses a construct rejected by the current Go toolchain's regexp
// package (the single-byte escape \C, non-ASCII Unicode named capture groups,
// or valid RE2 Unicode scripts such as Old_Italic rejected by Go 1.26).
var ErrUnsupportedRE2Syntax = errors.New("pattern uses valid RE2 syntax unsupported by Go regexp")

// re2CaptureNameTables matches IsValidCaptureName in upstream RE2 (re2/parse.cc),
// which permits Lu, Ll, Lt, Lm, Lo, Nl, Mn, Mc, Nd, and Pc without restricting
// the first character. Tables track the Go toolchain's unicode package rather
// than pinning a static Unicode version.
var re2CaptureNameTables = []*unicode.RangeTable{
	unicode.Lu,
	unicode.Ll,
	unicode.Lt,
	unicode.Lm,
	unicode.Lo,
	unicode.Nl,
	unicode.Mn,
	unicode.Mc,
	unicode.Nd,
	unicode.Pc,
}

// compileRE2 enforces upstream non-ICU RE2 syntax over Go's regexp package:
//   - Go-only \p/\P extensions (Cn, LC, ASCII, Assigned, category/script
//     aliases, and case/underscore/hyphen/space canonicalization) are rejected.
//   - Valid RE2 patterns using constructs rejected by the current Go
//     toolchain's regexp package (\C outside character classes, non-ASCII
//     Unicode named capture groups, and multi-word/mixed-case RE2 scripts on
//     Go 1.26) fail with an error wrapping ErrUnsupportedRE2Syntax once the
//     rest of the pattern is verified to parse cleanly.
func compileRE2(pattern string) (*regexp.Regexp, error) {
	rewritten, unsupportedReason, err := inspectRE2(pattern)
	if err != nil {
		return nil, err
	}
	if unsupportedReason == "" {
		return regexp.Compile(pattern)
	}
	if _, err := syntax.Parse(rewritten, syntax.Perl); err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("%w: %s", ErrUnsupportedRE2Syntax, unsupportedReason)
}

func inspectRE2(pattern string) (rewritten string, unsupportedReason string, err error) {
	var buf strings.Builder
	copied := 0
	replace := func(start, end int, repl, reason string) {
		if unsupportedReason == "" {
			buf.Grow(len(pattern))
			unsupportedReason = reason
		}
		buf.WriteString(pattern[copied:start])
		buf.WriteString(repl)
		copied = end
	}

	for i := 0; i < len(pattern); {
		switch pattern[i] {
		case '\\':
			if i+1 >= len(pattern) {
				i++
				continue
			}
			switch pattern[i+1] {
			case 'Q':
				if end := strings.Index(pattern[i+2:], `\E`); end >= 0 {
					i += end + 4
				} else {
					i = len(pattern)
				}
			case 'C':
				replace(i, i+2, ".", `single-byte escape \C`)
				i += 2
			case 'p', 'P':
				next, unsupportedSeq, err := scanRE2UnicodeClass(pattern, i)
				if err != nil {
					return "", "", err
				}
				if unsupportedSeq != "" {
					replace(i, next, `\pL`, fmt.Sprintf("Unicode character class %q", unsupportedSeq))
				}
				i = next
			default:
				_, size := utf8.DecodeRuneInString(pattern[i+1:])
				i += 1 + size
			}
		case '[':
			next, err := scanRE2CharClass(pattern, i, replace)
			if err != nil {
				return "", "", err
			}
			i = next
		case '(':
			if i+1 < len(pattern) && pattern[i+1] == '?' {
				nameStart := -1
				if i+4 < len(pattern) && pattern[i+2] == 'P' && pattern[i+3] == '<' {
					nameStart = i + 4
				} else if i+3 < len(pattern) && pattern[i+2] == '<' {
					nameStart = i + 3
				}
				if nameStart >= 0 {
					end := strings.IndexByte(pattern[nameStart:], '>')
					if end < 0 {
						// Unclosed named capture header is invalid in both RE2 and Go;
						// stop scanning so its contents are not rewritten.
						i = len(pattern)
						continue
					}
					nameEnd := nameStart + end
					name := pattern[nameStart:nameEnd]
					if !isASCIICaptureName(name) && isRE2UnicodeCaptureName(name) {
						replace(i, nameEnd+1, "(", fmt.Sprintf("non-ASCII named capture %q", name))
					}
					i = nameEnd + 1
					continue
				}
			}
			i++
		default:
			i++
		}
	}

	if unsupportedReason == "" {
		return pattern, "", nil
	}
	buf.WriteString(pattern[copied:])
	return buf.String(), unsupportedReason, nil
}

func scanRE2CharClass(pattern string, start int, onUnsupported func(start, end int, repl, reason string)) (int, error) {
	i := start + 1 // skip '['
	if i < len(pattern) && pattern[i] == '^' {
		i++
	}
	first := true
	for i < len(pattern) && (pattern[i] != ']' || first) {
		first = false
		if i+2 < len(pattern) && pattern[i] == '[' && pattern[i+1] == ':' {
			if end := strings.Index(pattern[i+2:], ":]"); end >= 0 {
				i += end + 4
				continue
			}
		}
		if i+1 < len(pattern) && pattern[i] == '\\' && (pattern[i+1] == 'p' || pattern[i+1] == 'P') {
			next, unsupportedSeq, err := scanRE2UnicodeClass(pattern, i)
			if err != nil {
				return 0, err
			}
			if unsupportedSeq != "" {
				onUnsupported(i, next, `\pL`, fmt.Sprintf("Unicode character class %q", unsupportedSeq))
			}
			i = next
			continue
		}
		if i+1 < len(pattern) && pattern[i] == '\\' && isPerlClassByte(pattern[i+1]) {
			i += 2
			continue
		}
		i = skipCharClassElement(pattern, i)
		if i+1 < len(pattern) && pattern[i] == '-' && pattern[i+1] != ']' {
			i = skipCharClassElement(pattern, i+1)
		}
	}
	if i < len(pattern) {
		i++ // skip closing ']'
	}
	return i, nil
}

func skipCharClassElement(pattern string, i int) int {
	if i >= len(pattern) {
		return len(pattern)
	}
	if pattern[i] == '\\' {
		if i+1 >= len(pattern) {
			return len(pattern)
		}
		_, size := utf8.DecodeRuneInString(pattern[i+1:])
		return i + 1 + size
	}
	_, size := utf8.DecodeRuneInString(pattern[i:])
	return i + size
}

func isPerlClassByte(b byte) bool {
	switch b {
	case 'd', 'D', 's', 'S', 'w', 'W':
		return true
	}
	return false
}

func scanRE2UnicodeClass(pattern string, start int) (int, string, error) {
	if start+2 >= len(pattern) {
		return len(pattern), "", nil
	}
	c, size := utf8.DecodeRuneInString(pattern[start+2:])
	var seq, name string
	var next int
	if c != '{' {
		if c == utf8.RuneError && size == 1 {
			return start + 3, "", nil
		}
		next = start + 2 + size
		seq = pattern[start:next]
		name = pattern[start+2 : next]
	} else {
		end := strings.IndexByte(pattern[start+3:], '}')
		if end < 0 {
			return len(pattern), "", nil
		}
		next = start + 3 + end + 1
		seq = pattern[start:next]
		name = pattern[start+3 : start+3+end]
		if !utf8.ValidString(name) {
			return next, "", nil
		}
	}
	name = strings.TrimPrefix(name, "^")
	if !isRE2UnicodeGroup(name) {
		return 0, "", fmt.Errorf("unicode character class %q is not supported by RE2", seq)
	}
	if !goRegexpSupportsUnicodeGroup(name) {
		return next, seq, nil
	}
	return next, "", nil
}

// goRegexpSupportsUnicodeGroup reports whether the current Go toolchain's
// regexp/syntax accepts name in \p{...}. Go 1.26 canonicalizes script names
// (stripping underscores and lowercasing letters after the first) without
// matching canonicalized unicode.Scripts keys, rejecting valid RE2 scripts
// such as Old_Italic and SignWriting; Go 1.27 fixes this.
func goRegexpSupportsUnicodeGroup(name string) bool {
	if isCanonicalTitleCase(name) {
		return true
	}
	_, err := syntax.Parse(`\p{`+name+`}`, syntax.Perl)
	return err == nil
}

func isCanonicalTitleCase(name string) bool {
	for i := 0; i < len(name); i++ {
		b := name[i]
		if i == 0 {
			if b < 'A' || b > 'Z' {
				return false
			}
			continue
		}
		if b < 'a' || b > 'z' {
			return false
		}
	}
	return name != ""
}

// isRE2UnicodeGroup mirrors LookupUnicodeGroup in upstream non-ICU RE2
// (re2/parse.cc): exact-match "Any", Unicode general categories excluding Cn
// and LC, and Unicode script names, without aliases or name canonicalization.
// Group names track the Go toolchain's unicode package rather than pinning a
// static Unicode version.
func isRE2UnicodeGroup(name string) bool {
	if name == "Any" {
		return true
	}
	if name == "Cn" || name == "LC" {
		return false
	}
	return unicode.Categories[name] != nil || unicode.Scripts[name] != nil
}

func isASCIICaptureName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		b := name[i]
		if (b < '0' || b > '9') && (b < 'A' || b > 'Z') && (b < 'a' || b > 'z') && b != '_' {
			return false
		}
	}
	return true
}

func isRE2UnicodeCaptureName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); {
		r, size := utf8.DecodeRuneInString(name[i:])
		if r == utf8.RuneError && size == 1 {
			return false
		}
		if !unicode.IsOneOf(re2CaptureNameTables, r) {
			return false
		}
		i += size
	}
	return true
}
