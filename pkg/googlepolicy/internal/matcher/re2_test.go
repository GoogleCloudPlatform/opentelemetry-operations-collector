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
	"regexp/syntax"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCompileStringRedactor_RE2Compatibility(t *testing.T) {
	t.Run("accepts valid RE2 patterns supported by Go regexp", func(t *testing.T) {
		valid := []string{
			`(?P<alpha>abc)`,
			`(?<alpha_1>abc)`,
			`(?P<1>abc)`,
			`\pL`,
			`\PL`,
			`\p{L}`,
			`\p{Lu}`,
			`\p{Co}`,
			`\p{Cs}`,
			`\p{^L}`,
			`\P{^Lu}`,
			`\p{Any}`,
			`\P{Any}`,
			`\p{Latin}`,
			`\p{Han}`,
			`\p{Common}`,
			`\p{Inherited}`,
			`(?i:\p{L})`,
			`[\p{L}\p{Nd}]`,
			`[\p{^Han}]`,
			`\Q\C\E`,
			`\Q(?P<α>abc)\E`,
			`\Q\p{Letter}\E`,
			`\Q\p{Cn}`,
			`\\C`,
			`\\\Q\C\E`,
			`\\p{Letter}`,
			`[(?P<α>abc)]`,
			`[(?<α>abc)]`,
			`[A-\]]`,
			`[A-[:alpha:]]`,
			`[[:alpha:]]`,
			`[[:^ascii:]]`,
			`[[:]]`,
			`[[:]`,
			`a\x{41}b`,
			`\777`,
			`\x{10FFFF}`,
			`{01}`,
			`(?)`,
		}
		for _, pattern := range valid {
			t.Run(pattern, func(t *testing.T) {
				fn, err := CompileStringRedactor(pattern, "X")
				require.NoError(t, err)
				require.NotNil(t, fn)
			})
		}
	})

	t.Run("handles multi-word and mixed-case RE2 scripts per Go toolchain regexp support", func(t *testing.T) {
		// Go 1.26's regexp/syntax rejects underscore/mixed-case unicode.Scripts
		// keys (fixed in Go 1.27); compile when supported and fail open otherwise.
		patterns := []string{
			`\p{Old_Italic}`,
			`\P{Old_Italic}`,
			`\p{^Old_Italic}`,
			`\p{SignWriting}`,
			`[\p{Old_Italic}-0]`,
			`[\p{Old_Italic}\p{SignWriting}]`,
		}
		for _, pattern := range patterns {
			t.Run(pattern, func(t *testing.T) {
				_, stdlibErr := syntax.Parse(pattern, syntax.Perl)
				fn, err := CompileStringRedactor(pattern, "X")
				if stdlibErr == nil {
					require.NoError(t, err)
					require.NotNil(t, fn)
					return
				}
				require.ErrorIs(t, err, ErrUnsupportedRE2Syntax)
				assert.ErrorContains(t, err, "unsupported redact regex")
				assert.Nil(t, fn)
			})
		}
		for _, bad := range []string{`\p{Old_Italic}[bad`, `\p{Old_Italic}\p{Letter}`, `[\p{Old_Italic}\C]`, `[a-\p{Old_Italic}]`} {
			t.Run(bad, func(t *testing.T) {
				fn, err := CompileStringRedactor(bad, "X")
				require.Error(t, err)
				assert.NotErrorIs(t, err, ErrUnsupportedRE2Syntax)
				assert.ErrorContains(t, err, "invalid redact regex")
				assert.Nil(t, fn)
			})
		}
	})

	t.Run("classifies valid RE2 syntax omitted by Go regexp as unsupported", func(t *testing.T) {
		unsupported := []string{
			`\C`,
			`a\Cb`,
			`\C+`,
			`\C{2,4}?`,
			`(\C|a)`,
			`^\C$`,
			`\\\C`,
			`\Qfoo\E\C`,
			`\\Q\C`,
			`[\\]\C`,
			`[A-\\]\C`,
			`[[:alpha:]]\C`,
			`[[:]\C`,
			`[[a]\C]`,
			`[A-[:alpha:]\C]`,
			`[\x5b:alpha:]\C]`,
			`[\x5a-[:alpha:]\C]`,
			`\0(?P<α>a)`,
			`\pL\C`,
			`\p{L}\C`,
			`(?P<α>abc)`,
			`(?<α>abc)`,
			`(?P<α>a)(?P<α>b)`,
			`(?P<α>(?<β>b))`,
			`(?P<α>\C)`,
			`(?P<α>a){0}`,
			`(?P<α>a){1000}`,
			// One representative from each RE2 capture-name Unicode category:
			// Lu, Ll, Lt, Lm, Lo, Nl, Mn, Mc, Nd, Pc.
			"(?P<\u0391>a)", // Lu
			"(?P<\u03b1>a)", // Ll
			"(?P<\u01c5>a)", // Lt
			"(?P<\u02b0>a)", // Lm
			"(?P<\u4e2d>a)", // Lo
			"(?P<\u2160>a)", // Nl
			"(?P<\u0301>a)", // Mn (leading combining mark allowed by RE2)
			"(?P<_\u0301>a)",
			"(?P<\u0903>a)", // Mc
			"(?P<\u0661>a)", // Nd
			"(?P<\uff3f>a)", // Pc
			`(?i:(?P<café>secret))`,
		}
		for _, pattern := range unsupported {
			t.Run(pattern, func(t *testing.T) {
				fn, err := CompileStringRedactor(pattern, "X")
				require.ErrorIs(t, err, ErrUnsupportedRE2Syntax)
				assert.ErrorContains(t, err, "unsupported redact regex")
				assert.Nil(t, fn)
			})
		}
	})

	t.Run("rejects Go-only Unicode class extensions as invalid RE2", func(t *testing.T) {
		goOnly := []string{
			`\p{Cn}`,
			`\P{Cn}`,
			`\p{^Cn}`,
			`\P{^Cn}`,
			`\p{LC}`,
			`\P{LC}`,
			`\p{^LC}`,
			`\p{ASCII}`,
			`\P{ASCII}`,
			`\p{Ascii}`,
			`\p{ascii}`,
			`\p{Assigned}`,
			`\P{Assigned}`,
			`\p{assigned}`,
			`\p{Letter}`,
			`\p{Decimal_Number}`,
			`\p{Lowercase_Letter}`,
			`\p{Cased_Letter}`,
			`\p{Unassigned}`,
			`\pl`,
			`\p{l}`,
			`\p{lu}`,
			`\p{LU}`,
			`\p{latin}`,
			`\p{LATIN}`,
			`\p{Old-Italic}`,
			`\p{OldItalic}`,
			`\p{Old Italic}`,
			`\p{old_italic}`,
			`\p{Signwriting}`,
			`\p{any}`,
			`\p{ANY}`,
			`\p{L_u}`,
			`\p{_L}`,
			`\p{-L}`,
			`\p{ L }`,
			`(?i:\pl)`,
			`[a-z\p{Letter}]`,
			`[[:alpha:]\p{Cn}]`,
			`[]\p{ASCII}]`,
			`[\P{^LC}]`,
			`\Qfoo\E\p{Letter}`,
			`\Qfoo\\E\p{Letter}`,
			`\\\p{Letter}`,
		}
		for _, pattern := range goOnly {
			t.Run(pattern, func(t *testing.T) {
				fn, err := CompileStringRedactor(pattern, "X")
				require.Error(t, err)
				assert.NotErrorIs(t, err, ErrUnsupportedRE2Syntax)
				assert.ErrorContains(t, err, "invalid redact regex")
				assert.Nil(t, fn)
			})
		}
	})

	t.Run("rejects invalid RE2 even when combined with unsupported constructs", func(t *testing.T) {
		invalid := []string{
			`[invalid`,
			`[\C]`,
			`[]\C]`,
			`[^]\C]`,
			`[\]\C]`,
			`[A-\]\C]`,
			`[[:alpha:]\C]`,
			`[\d-[:alpha:]\C]`,
			`[\p{L}-[:alpha:]\C]`,
			`[a-\x5d\C]`,
			`[a-\C]`,
			`[a-\p{Letter}]`,
			`[a-\p{Letter}]\C`,
			`a[\C`,
			`[\Q\p{Letter}\E]`,
			`\C**`,
			`\\Q\C\E`,
			`\C\p{Letter}`,
			`\p{Letter}\C`,
			`(?P<α>\p{Letter})`,
			`(?P<α>\p{White_Space})`,
			`(?P<α>[unclosed)`,
			`(?P<α>a`,
			`(?P<α>a))`,
			`(?P<α>+)`,
			`(?P<α>a\1)`,
			`(?P<α>a){1001}`,
			`(?P<α>a)(?P<bad\C>b)`,
			`(?P<α>a)(?P<bad`,
			`\C(?P<α`,
			`(?P<α`,
			`(?<α`,
			`(?P<`,
			`(?<`,
			`(?P<>a)`,
			`(?<>a)`,
			`(?P<α-β>a)`,
			`(?P<α β>a)`,
			`(?P<a.b>a)`,
			"(?P<\u00b2>a)", // No
			"(?P<\u20dd>a)", // Me
			"(?P<€>a)",      // Sc
			"(?P<😀>a)",      // So
			`(?'α'a)`,
			`(?=foo)bar`,
			`(?!foo)bar`,
			`(?<=foo)bar`,
			`(?<!foo)bar`,
			`(?<=a)\C`,
			`(?<=a>)\C`,
			`\p`,
			`\p{`,
			`[\p`,
			`[\p{`,
			`[\p]`,
			`\p{}`,
			`\p{^}`,
			`\p{^^L}`,
			`\p^`,
			`\C\p{`,
			`\p{\C`,
			`\p{White_Space}`,
			`\p{gc=Lu}`,
			`\p{InBasic_Latin}`,
			`\p{IsLatin}`,
			`(?P<α` + "\xff" + `>a)`,
			"\\C\xff",
			`\Q` + "\xff" + `\E`,
			`\p` + "\xff",
			`\p{L` + "\xff" + `}`,
			`[A-\`,
			`\x\C`,
			`[a-\x{]\C]`,
			`(a{100}){100}`,
		}
		for _, pattern := range invalid {
			t.Run(pattern, func(t *testing.T) {
				fn, err := CompileStringRedactor(pattern, "X")
				require.Error(t, err)
				assert.NotErrorIs(t, err, ErrUnsupportedRE2Syntax)
				assert.ErrorContains(t, err, "invalid redact regex")
				assert.Nil(t, fn)
			})
		}
	})
}

func FuzzCompileStringRedactor(f *testing.F) {
	seeds := []string{
		`(?P<α>abc)`,
		`(?<α>abc)`,
		`\C`,
		`[\C]`,
		`[[:alpha:]\C]`,
		`[A-[:alpha:]\C]`,
		`\p{Letter}`,
		`\p{Any}`,
		`\p{Cn}`,
		`\p{SignWriting}`,
		`\Q\p{Letter}\E`,
		`\Qfoo\\E\C`,
		`(?P<α>[unclosed)`,
		`[a-\x{]\C]`,
		`(?P<α` + "\xff" + `>a)`,
		`[A-\`,
	}
	for _, s := range seeds {
		f.Add(s, "[REDACTED]", "hello abc 123")
	}
	f.Fuzz(func(t *testing.T, pattern, replacement, input string) {
		fn, err := CompileStringRedactor(pattern, replacement)
		if err != nil {
			if fn != nil {
				t.Fatalf("expected nil redactor on error %v", err)
			}
			return
		}
		if fn == nil {
			t.Fatal("expected non-nil redactor when err is nil")
		}
		_, _ = fn(input)
	})
}
