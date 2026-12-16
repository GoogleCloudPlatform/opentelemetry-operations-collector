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

package journaldsource

import (
	"context"
	"math"
	"testing"
	"unicode/utf8"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/entry"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator/helper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/confmap"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

type captureOperator struct {
	helper.BasicOperator
	entries []*entry.Entry
}

func (*captureOperator) CanProcess() bool { return true }
func (c *captureOperator) Process(_ context.Context, e *entry.Entry) error {
	c.entries = append(c.entries, e)
	return nil
}
func (c *captureOperator) ProcessBatch(_ context.Context, es []*entry.Entry) error {
	c.entries = append(c.entries, es...)
	return nil
}
func (*captureOperator) CanOutput() bool                      { return false }
func (*captureOperator) Outputs() []operator.Operator         { return nil }
func (*captureOperator) GetOutputIDs() []string               { return nil }
func (*captureOperator) SetOutputs([]operator.Operator) error { return nil }
func (*captureOperator) SetOutputIDs([]string)                {}

func floatBytes(bs ...byte) []any {
	out := make([]any, len(bs))
	for i, b := range bs {
		out[i] = float64(b)
	}
	return out
}

func buildDecodeOperator(t *testing.T, raw map[string]any) (operator.Operator, *captureOperator, *observer.ObservedLogs) {
	t.Helper()
	var opCfg operator.Config
	require.NoError(t, confmap.NewFromStringMap(raw).Unmarshal(&opCfg))

	core, logs := observer.New(zapcore.WarnLevel)
	set := component.TelemetrySettings{Logger: zap.New(core)}
	op, err := opCfg.Build(set)
	require.NoError(t, err)

	basic, err := helper.NewBasicConfig("sink", "sink").Build(set)
	require.NoError(t, err)
	sink := &captureOperator{BasicOperator: basic}
	op.SetOutputIDs([]string{sink.ID()})
	require.NoError(t, op.SetOutputs([]operator.Operator{sink}))
	return op, sink, logs
}

func TestDecodeBytesOperator_UnmarshalAndProcess(t *testing.T) {
	t.Parallel()

	op, sink, logs := buildDecodeOperator(t, map[string]any{
		"type": decodeBytesOperatorType,
		"id":   decodeBytesOperatorID,
	})
	assert.Equal(t, decodeBytesOperatorType, op.Type())
	assert.Equal(t, decodeBytesOperatorID, op.ID())

	sharedRepeated := []any{"plain", floatBytes('A', 0xff, 'B')}
	sharedInvalidRepeated := []any{floatBytes('A', 0xff), []any{float64(65), float64(256)}}

	tests := []struct {
		name string
		body any
		want any
	}{
		{
			name: "valid utf8 strings including tab untouched",
			body: map[string]any{"MESSAGE": "hello\tworld café", "PRIORITY": "6"},
			want: map[string]any{"MESSAGE": "hello\tworld café", "PRIORITY": "6"},
		},
		{
			name: "single invalid utf8 byte 0xff",
			body: map[string]any{"MESSAGE": floatBytes('K', 'E', 'E', 'P', ' ', 0xff, ' ', 'S')},
			want: map[string]any{"MESSAGE": "KEEP \ufffd S"},
		},
		{
			name: "contiguous invalid utf8 run collapses to single replacement",
			body: map[string]any{"MESSAGE": floatBytes('a', 0xff, 0xfe, 'b')},
			want: map[string]any{"MESSAGE": "a\ufffdb"},
		},
		{
			name: "truncated utf8, overlong nul, and utf8 surrogate",
			body: map[string]any{
				"TRUNC":     floatBytes(0xc3, 'x'),
				"OVERLONG":  floatBytes(0xc0, 0x80),
				"SURROGATE": floatBytes(0xed, 0xa0, 0x80),
				"EMOJI_CUT": floatBytes(0xf0, 0x9f, 0x98),
				"EMOJI_OK":  floatBytes(0xf0, 0x9f, 0x98, 0x80),
			},
			want: map[string]any{
				"TRUNC":     "\ufffdx",
				"OVERLONG":  "\ufffd",
				"SURROGATE": "\ufffd",
				"EMOJI_CUT": "\ufffd",
				"EMOJI_OK":  "😀",
			},
		},
		{
			name: "control characters nul ansi cr bel preserved in decoded string",
			body: map[string]any{
				"NUL":  floatBytes('a', 0x00, 'b'),
				"ANSI": floatBytes('a', 0x1b, '[', '3', '1', 'm', 'r', 0x1b, '[', '0', 'm'),
				"CR":   floatBytes('a', 0x0d, 'b'),
				"BEL":  floatBytes('a', 0x07, 'b'),
			},
			want: map[string]any{
				"NUL":  "a\x00b",
				"ANSI": "a\x1b[31mr\x1b[0m",
				"CR":   "a\rb",
				"BEL":  "a\x07b",
			},
		},
		{
			name: "valid multibyte utf8 mixed with control char and invalid byte",
			body: map[string]any{"MESSAGE": floatBytes('c', 'a', 'f', 0xc3, 0xa9, ' ', 0x1b, ' ', 0xff)},
			want: map[string]any{"MESSAGE": "café \x1b \ufffd"},
		},
		{
			name: "boundary byte values 0 and 255",
			body: map[string]any{"B0": floatBytes(0), "B255": floatBytes(255), "B127": floatBytes(127)},
			want: map[string]any{"B0": "\x00", "B255": "\ufffd", "B127": "\x7f"},
		},
		{
			name: "non-message fields decoded too",
			body: map[string]any{
				"MESSAGE":      "plain",
				"CUSTOM_FIELD": floatBytes('s', 'e', 'c', 'r', 'e', 't', 0xff),
				"_CMDLINE":     floatBytes('/', 'b', 'i', 'n', '/', 'a', 0x00, 'b'),
			},
			want: map[string]any{
				"MESSAGE":      "plain",
				"CUSTOM_FIELD": "secret\ufffd",
				"_CMDLINE":     "/bin/a\x00b",
			},
		},
		{
			name: "raw invalid utf8 string sanitized",
			body: map[string]any{"MESSAGE": "bad\xffstr"},
			want: map[string]any{"MESSAGE": "bad\ufffdstr"},
		},
		{
			name: "repeated string array preserved",
			body: map[string]any{"MESSAGE": []any{"DUP_FIRST", "DUP_SECOND"}},
			want: map[string]any{"MESSAGE": []any{"DUP_FIRST", "DUP_SECOND"}},
		},
		{
			name: "repeated field mixing string, byte array, invalid string, and nil",
			body: map[string]any{"MESSAGE": []any{"plain", floatBytes('A', 0xff, 'B'), "bad\xff", nil}},
			want: map[string]any{"MESSAGE": []any{"plain", "A\ufffdB", "bad\ufffd", nil}},
		},
		{
			name: "repeated field of multiple byte arrays",
			body: map[string]any{"MESSAGE": []any{floatBytes('A', 0x00), floatBytes('B', 0x1b)}},
			want: map[string]any{"MESSAGE": []any{"A\x00", "B\x1b"}},
		},
		{
			name: "repeated field does not mutate input slice",
			body: map[string]any{"MESSAGE": sharedRepeated},
			want: map[string]any{"MESSAGE": []any{"plain", "A\ufffdB"}},
		},
		{
			name: "null field preserved",
			body: map[string]any{"BIG": nil},
			want: map[string]any{"BIG": nil},
		},
		{
			name: "empty slice preserved",
			body: map[string]any{"EMPTY": []any{}},
			want: map[string]any{"EMPTY": []any{}},
		},
		{
			name: "out-of-range, fractional, negative, and non-finite arrays preserved",
			body: map[string]any{
				"HIGH": []any{float64(65), float64(256)},
				"NEG":  []any{float64(65), float64(-1)},
				"FRAC": []any{float64(65), 1.5},
				"PINF": []any{float64(65), math.Inf(1)},
				"NINF": []any{float64(65), math.Inf(-1)},
			},
			want: map[string]any{
				"HIGH": []any{float64(65), float64(256)},
				"NEG":  []any{float64(65), float64(-1)},
				"FRAC": []any{float64(65), 1.5},
				"PINF": []any{float64(65), math.Inf(1)},
				"NINF": []any{float64(65), math.Inf(-1)},
			},
		},
		{
			name: "mixed or partially invalid arrays preserved unchanged",
			body: map[string]any{
				"MIXED":        []any{float64(65), "str"},
				"PARTIAL_NEST": sharedInvalidRepeated,
				"EMPTY_NEST":   []any{[]any{}},
				"DEEP_NEST":    []any{[]any{[]any{float64(65)}}},
			},
			want: map[string]any{
				"MIXED":        []any{float64(65), "str"},
				"PARTIAL_NEST": []any{floatBytes('A', 0xff), []any{float64(65), float64(256)}},
				"EMPTY_NEST":   []any{[]any{}},
				"DEEP_NEST":    []any{[]any{[]any{float64(65)}}},
			},
		},
		{
			name: "non-map body is a no-op",
			body: "scalar body",
			want: "scalar body",
		},
	}

	ctx := context.Background()
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sink.entries = nil
			e := entry.New()
			e.Body = tc.body
			require.NoError(t, op.Process(ctx, e))
			require.Len(t, sink.entries, 1)
			assert.Equal(t, tc.want, sink.entries[0].Body)
		})
	}

	// Verify NaN element leaves slice untouched (NaN != NaN so check separately).
	sink.entries = nil
	nanEntry := entry.New()
	nanEntry.Body = map[string]any{"NAN": []any{float64(65), math.NaN()}}
	require.NoError(t, op.Process(ctx, nanEntry))
	require.Len(t, sink.entries, 1)
	nanSlice, ok := sink.entries[0].Body.(map[string]any)["NAN"].([]any)
	require.True(t, ok)
	require.Len(t, nanSlice, 2)
	assert.Equal(t, float64(65), nanSlice[0])
	assert.True(t, math.IsNaN(nanSlice[1].(float64)))

	// Verify -0.0 leaves slice untouched (math.Signbit distinguishes -0.0 from 0.0).
	sink.entries = nil
	negZeroEntry := entry.New()
	negZeroEntry.Body = map[string]any{"NEGZERO": []any{math.Copysign(0, -1)}}
	require.NoError(t, op.Process(ctx, negZeroEntry))
	require.Len(t, sink.entries, 1)
	negZeroSlice, ok := sink.entries[0].Body.(map[string]any)["NEGZERO"].([]any)
	require.True(t, ok)
	require.Len(t, negZeroSlice, 1)
	assert.True(t, math.Signbit(negZeroSlice[0].(float64)))

	// Verify sharedRepeated was cloned before modifying element 1.
	assert.Equal(t, floatBytes('A', 0xff, 'B'), sharedRepeated[1])
	assert.Equal(t, floatBytes('A', 0xff), sharedInvalidRepeated[0])

	// Verify ProcessBatch transforms all entries.
	sink.entries = nil
	e1, e2 := entry.New(), entry.New()
	e1.Body = map[string]any{"MESSAGE": floatBytes('o', 'k', 0xff)}
	e2.Body = map[string]any{"MESSAGE": []any{"one", "two"}}
	require.NoError(t, op.ProcessBatch(ctx, []*entry.Entry{e1, e2}))
	require.Len(t, sink.entries, 2)
	assert.Equal(t, map[string]any{"MESSAGE": "ok\ufffd"}, sink.entries[0].Body)
	assert.Equal(t, map[string]any{"MESSAGE": []any{"one", "two"}}, sink.entries[1].Body)

	assert.Empty(t, logs.All(), "expected no warn/error logs from decode operator")
}

func TestDecodeBytesOperator_InvalidConfig(t *testing.T) {
	t.Parallel()

	var opCfg operator.Config
	require.NoError(t, confmap.NewFromStringMap(map[string]any{
		"type":     decodeBytesOperatorType,
		"on_error": "not_a_mode",
	}).Unmarshal(&opCfg))
	_, err := opCfg.Build(component.TelemetrySettings{Logger: zap.NewNop()})
	require.Error(t, err)
}

func FuzzDecodeByteArray(f *testing.F) {
	f.Add([]byte("hello"))
	f.Add([]byte{0x00, 0x07, 0x0d, 0x1b, 0xff, 0xfe})
	f.Add([]byte{0xc3, 0xa9, 0xc3, 0x28})
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, raw []byte) {
		got, ok := decodeByteArray(floatBytes(raw...))
		if len(raw) == 0 {
			assert.False(t, ok)
			assert.Empty(t, got)
			return
		}
		assert.True(t, ok)
		assert.True(t, utf8.ValidString(got), "decoded output must be valid UTF-8 for input %x", raw)
		if utf8.Valid(raw) {
			assert.Equal(t, string(raw), got)
		}
	})
}
