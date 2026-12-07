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
	"math"
	"testing"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"google.golang.org/protobuf/types/known/emptypb"
)

func intValue(v int64) *policyv1.Value {
	return &policyv1.Value{Kind: &policyv1.Value_IntValue{IntValue: v}}
}

func strValue(v string) *policyv1.Value {
	return &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: v}}
}

func bytesValue(v []byte) *policyv1.Value {
	return &policyv1.Value{Kind: &policyv1.Value_BytesValue{BytesValue: v}}
}

func intNumeric(v int64) *policyv1.NumericValue {
	return &policyv1.NumericValue{Kind: &policyv1.NumericValue_IntValue{IntValue: v}}
}

func doubleNumeric(v float64) *policyv1.NumericValue {
	return &policyv1.NumericValue{Kind: &policyv1.NumericValue_DoubleValue{DoubleValue: v}}
}

func predExists() *policyv1.Predicate {
	return &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{Existence: &emptypb.Empty{}}}
}

func predEquals(v *policyv1.Value) *policyv1.Predicate {
	return &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{Equality: v}}
}

func predGlob(pattern string) *policyv1.Predicate {
	return &policyv1.Predicate{Kind: &policyv1.Predicate_Glob{Glob: pattern}}
}

func predGt(n *policyv1.NumericValue) *policyv1.Predicate {
	return &policyv1.Predicate{Kind: &policyv1.Predicate_ExclusiveMinimum{ExclusiveMinimum: n}}
}

func predGte(n *policyv1.NumericValue) *policyv1.Predicate {
	return &policyv1.Predicate{Kind: &policyv1.Predicate_InclusiveMinimum{InclusiveMinimum: n}}
}

func predLt(n *policyv1.NumericValue) *policyv1.Predicate {
	return &policyv1.Predicate{Kind: &policyv1.Predicate_ExclusiveMaximum{ExclusiveMaximum: n}}
}

func predLte(n *policyv1.NumericValue) *policyv1.Predicate {
	return &policyv1.Predicate{Kind: &policyv1.Predicate_InclusiveMaximum{InclusiveMaximum: n}}
}

func predContains(v *policyv1.Value) *policyv1.Predicate {
	return &policyv1.Predicate{Kind: &policyv1.Predicate_Containment{Containment: v}}
}

func mustCompile(t *testing.T, predicate *policyv1.Predicate) Predicate {
	t.Helper()
	p, err := CompilePredicate(predicate, false)
	require.NoError(t, err)
	return p
}

// TestCompilePredicateRejectsMalformed asserts that a policy carrying a
// predicate the engine cannot honour is rejected at load time rather than
// silently never matching at runtime.
func TestCompilePredicateRejectsMalformed(t *testing.T) {
	nanVal := &policyv1.Value{Kind: &policyv1.Value_DoubleValue{DoubleValue: math.NaN()}}
	posInfVal := &policyv1.Value{Kind: &policyv1.Value_DoubleValue{DoubleValue: math.Inf(1)}}
	negInfVal := &policyv1.Value{Kind: &policyv1.Value_DoubleValue{DoubleValue: math.Inf(-1)}}

	tests := []struct {
		name      string
		predicate *policyv1.Predicate
		wantErr   error
	}{
		{"nil predicate", nil, ErrMissingPredicate},
		{"unset predicate oneof", &policyv1.Predicate{}, ErrMissingPredicate},
		{"equals with nil value", predEquals(nil), ErrMissingPredicate},
		{"equals with unset value oneof", predEquals(&policyv1.Value{}), ErrMissingPredicate},
		{"equals with NaN double_value", predEquals(nanVal), ErrNonFiniteDouble},
		{"equals with +Inf double_value", predEquals(posInfVal), ErrNonFiniteDouble},
		{"equals with -Inf double_value", predEquals(negInfVal), ErrNonFiniteDouble},
		{"contains with unset value oneof", predContains(&policyv1.Value{}), ErrMissingPredicate},
		{"contains with NaN double_value", predContains(nanVal), ErrNonFiniteDouble},
		{"contains with +Inf double_value", predContains(posInfVal), ErrNonFiniteDouble},
		{"contains with -Inf double_value", predContains(negInfVal), ErrNonFiniteDouble},
		{"gt with nil numeric", predGt(nil), ErrMissingPredicate},
		{"gt with unset numeric oneof", predGt(&policyv1.NumericValue{}), ErrMissingPredicate},
		{"gt with NaN double_value", predGt(doubleNumeric(math.NaN())), ErrNonFiniteDouble},
		{"gte with +Inf double_value", predGte(doubleNumeric(math.Inf(1))), ErrNonFiniteDouble},
		{"lt with -Inf double_value", predLt(doubleNumeric(math.Inf(-1))), ErrNonFiniteDouble},
		{"lte with unset numeric oneof", predLte(&policyv1.NumericValue{}), ErrMissingPredicate},
		{"lte with NaN double_value", predLte(doubleNumeric(math.NaN())), ErrNonFiniteDouble},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := CompilePredicate(tt.predicate, false)
			require.ErrorIs(t, err, tt.wantErr)
		})
	}
}

func TestPredicateExists(t *testing.T) {
	pred := mustCompile(t, predExists())
	assert.True(t, pred("val", true))
	assert.False(t, pred("", false))
}

func TestPredicateNegate(t *testing.T) {
	pred, err := CompilePredicate(predExists(), true)
	require.NoError(t, err)
	assert.False(t, pred("val", true))
	assert.True(t, pred("", false))
}

func TestPredicateGlob(t *testing.T) {
	pred := mustCompile(t, predGlob("hello*?"))
	assert.True(t, pred("hello_world!", true))
	assert.True(t, pred("hello!", true))
	assert.True(t, pred("hello🎉", true))
	assert.False(t, pred("hello", true))
	assert.False(t, pred("HELLO!", true))
	assert.False(t, pred("prefix_hello!", true))
	assert.False(t, pred(int64(42), true))
	assert.False(t, pred(42, true))
	assert.False(t, pred(true, true))
	assert.False(t, pred(nil, false))

	emptyPred := mustCompile(t, predGlob(""))
	assert.True(t, emptyPred("", true))
	assert.False(t, emptyPred("a", true))

	starOnlyPred := mustCompile(t, predGlob("**"))
	assert.True(t, starOnlyPred("", true))
	assert.True(t, starOnlyPred("anything", true))
}

func TestPredicateGlobOnIDs(t *testing.T) {
	traceID := pcommon.TraceID([16]byte{0xaa, 0xbb})
	spanID := pcommon.SpanID([8]byte{0xcc, 0xdd})

	pred := mustCompile(t, predGlob("aabb*"))
	assert.True(t, pred(traceID, true))

	spanPred := mustCompile(t, predGlob("ccdd*"))
	assert.True(t, spanPred(spanID, true))
}

func TestPredicateEquals(t *testing.T) {
	t.Run("int widens across Go integer types", func(t *testing.T) {
		pred := mustCompile(t, predEquals(intValue(100)))
		assert.True(t, pred(int64(100), true))
		assert.True(t, pred(100, true))
		assert.True(t, pred(int32(100), true))
		assert.True(t, pred(uint64(100), true))
		assert.True(t, pred(uint32(100), true))
		assert.False(t, pred("not-an-int", true))
	})

	t.Run("double widens across Go float types", func(t *testing.T) {
		pred := mustCompile(t, predEquals(&policyv1.Value{Kind: &policyv1.Value_DoubleValue{DoubleValue: 3.5}}))
		assert.True(t, pred(3.5, true))
		assert.True(t, pred(float32(3.5), true))
		assert.False(t, pred("str", true))
	})

	t.Run("bool", func(t *testing.T) {
		pred := mustCompile(t, predEquals(&policyv1.Value{Kind: &policyv1.Value_BoolValue{BoolValue: true}}))
		assert.True(t, pred(true, true))
		assert.False(t, pred(false, true))
	})

	t.Run("bytes", func(t *testing.T) {
		pred := mustCompile(t, predEquals(bytesValue([]byte{1, 2, 3})))
		assert.True(t, pred([]byte{1, 2, 3}, true))
		assert.False(t, pred([]byte{4, 5}, true))
	})

	t.Run("trace and span IDs match as lowercase hex string only, not raw bytes", func(t *testing.T) {
		traceID := pcommon.TraceID([16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})
		spanID := pcommon.SpanID([8]byte{1, 2, 3, 4, 5, 6, 7, 8})

		asString := mustCompile(t, predEquals(strValue(traceID.String())))
		assert.True(t, asString(traceID, true))

		asBytes := mustCompile(t, predEquals(bytesValue(traceID[:])))
		assert.False(t, asBytes(traceID, true))

		containsBytes := mustCompile(t, predContains(bytesValue([]byte{1, 2, 3})))
		assert.False(t, containsBytes(traceID, true))

		spanAsString := mustCompile(t, predEquals(strValue(spanID.String())))
		assert.True(t, spanAsString(spanID, true))

		spanAsBytes := mustCompile(t, predEquals(bytesValue(spanID[:])))
		assert.False(t, spanAsBytes(spanID, true))

		spanContainsBytes := mustCompile(t, predContains(bytesValue([]byte{1, 2, 3})))
		assert.False(t, spanContainsBytes(spanID, true))
	})
}

func TestExactInt64Float64Comparisons(t *testing.T) {
	const pow53 int64 = 1 << 53
	pow53Float := float64(pow53)
	doubleVal := func(v float64) *policyv1.Value {
		return &policyv1.Value{Kind: &policyv1.Value_DoubleValue{DoubleValue: v}}
	}

	tests := []struct {
		name      string
		predicate *policyv1.Predicate
		val       any
		want      bool
	}{
		// Above 2^53: int64 target vs double_value predicate
		{"2^53+1 equals double(2^53) is false", predEquals(doubleVal(pow53Float)), pow53 + 1, false},
		{"2^53 equals double(2^53) is true", predEquals(doubleVal(pow53Float)), pow53, true},
		{"2^53-1 equals double(2^53) is false", predEquals(doubleVal(pow53Float)), pow53 - 1, false},
		{"2^53+1 gt double(2^53) is true", predGt(doubleNumeric(pow53Float)), pow53 + 1, true},
		{"2^53+1 lte double(2^53) is false", predLte(doubleNumeric(pow53Float)), pow53 + 1, false},
		{"2^53-1 lt double(2^53) is true", predLt(doubleNumeric(pow53Float)), pow53 - 1, true},
		{"-(2^53+1) equals double(-2^53) is false", predEquals(doubleVal(-pow53Float)), -pow53 - 1, false},
		{"-(2^53+1) lt double(-2^53) is true", predLt(doubleNumeric(-pow53Float)), -pow53 - 1, true},

		// Above 2^53: float64 target vs int_value predicate
		{"double(2^53) equals int(2^53+1) is false", predEquals(intValue(pow53 + 1)), pow53Float, false},
		{"double(2^53) equals int(2^53) is true", predEquals(intValue(pow53)), pow53Float, true},
		{"double(2^53) lt int(2^53+1) is true", predLt(intNumeric(pow53 + 1)), pow53Float, true},
		{"double(2^53) gte int(2^53+1) is false", predGte(intNumeric(pow53 + 1)), pow53Float, false},
		{"double(-2^53) gt int(-(2^53+1)) is true", predGt(intNumeric(-pow53 - 1)), -pow53Float, true},

		// 64-bit boundary values around MinInt64 and MaxInt64
		{"MaxInt64 equals double(2^63) is false", predEquals(doubleVal(0x1p63)), int64(math.MaxInt64), false},
		{"MaxInt64 lt double(2^63) is true", predLt(doubleNumeric(0x1p63)), int64(math.MaxInt64), true},
		{"MaxInt64 gt nextafter(2^63, 0) is true", predGt(doubleNumeric(math.Nextafter(0x1p63, 0))), int64(math.MaxInt64), true},
		{"double(2^63) gt MaxInt64 is true", predGt(intNumeric(math.MaxInt64)), float64(0x1p63), true},
		{"double(2^63) equals MaxInt64 is false", predEquals(intValue(math.MaxInt64)), float64(0x1p63), false},
		{"MinInt64 equals double(-2^63) is true", predEquals(doubleVal(-0x1p63)), int64(math.MinInt64), true},
		{"MinInt64+1 equals double(-2^63) is false", predEquals(doubleVal(-0x1p63)), int64(math.MinInt64) + 1, false},
		{"MinInt64+1 gt double(-2^63) is true", predGt(doubleNumeric(-0x1p63)), int64(math.MinInt64) + 1, true},
		{"MinInt64 gt nextafter(-2^63, -Inf) is true", predGt(doubleNumeric(math.Nextafter(-0x1p63, math.Inf(-1)))), int64(math.MinInt64), true},
		{"double(-2^63) equals MinInt64 is true", predEquals(intValue(math.MinInt64)), float64(-0x1p63), true},
		{"double(-2^63) lt MinInt64+1 is true", predLt(intNumeric(math.MinInt64 + 1)), float64(-0x1p63), true},

		// Fractional, negative-zero, and subnormal values
		{"int(0) equals -0.0 is true", predEquals(doubleVal(math.Copysign(0, -1))), int64(0), true},
		{"-0.0 equals int(0) is true", predEquals(intValue(0)), math.Copysign(0, -1), true},
		{"int(1) lt 1.5 is true", predLt(doubleNumeric(1.5)), int64(1), true},
		{"int(2) gt 1.5 is true", predGt(doubleNumeric(1.5)), int64(2), true},
		{"int(-1) gt -1.5 is true", predGt(doubleNumeric(-1.5)), int64(-1), true},
		{"int(-2) lt -1.5 is true", predLt(doubleNumeric(-1.5)), int64(-2), true},
		{"int(0) gt -0.5 is true", predGt(doubleNumeric(-0.5)), int64(0), true},
		{"int(-1) lt -0.5 is true", predLt(doubleNumeric(-0.5)), int64(-1), true},
		{"int(0) lt SmallestNonzeroFloat64 is true", predLt(doubleNumeric(math.SmallestNonzeroFloat64)), int64(0), true},
		{"int(0) gt -SmallestNonzeroFloat64 is true", predGt(doubleNumeric(-math.SmallestNonzeroFloat64)), int64(0), true},
		{"-1.5 lt int(-1) is true", predLt(intNumeric(-1)), -1.5, true},
		{"-1.5 gt int(-2) is true", predGt(intNumeric(-2)), -1.5, true},

		// Runtime ±Inf targets
		{"+Inf gt MaxInt64 is true", predGt(intNumeric(math.MaxInt64)), math.Inf(1), true},
		{"-Inf lt MinInt64 is true", predLt(intNumeric(math.MinInt64)), math.Inf(-1), true},
		{"+Inf equals MaxInt64 is false", predEquals(intValue(math.MaxInt64)), math.Inf(1), false},

		// Large uint64 values (> MaxInt64) do not overflow to negative
		{"MaxUint64 gt MaxInt64 is true", predGt(intNumeric(math.MaxInt64)), uint64(math.MaxUint64), true},
		{"MaxUint64 equals -1 is false", predEquals(intValue(-1)), uint64(math.MaxUint64), false},
		{"MaxUint64 lt double(2^64) is true", predLt(doubleNumeric(0x1p64)), uint64(math.MaxUint64), true},
		{"MaxUint64 equals double(2^64) is false", predEquals(doubleVal(0x1p64)), uint64(math.MaxUint64), false},
		{"uint64(2^63) equals double(2^63) is true", predEquals(doubleVal(0x1p63)), uint64(1) << 63, true},
		{"uint64(2^63+1) gt double(2^63) is true", predGt(doubleNumeric(0x1p63)), (uint64(1) << 63) + 1, true},

		// Slice containment uses exact numeric equality
		{"slice contains double(2^53) does not match int(2^53+1)", predContains(doubleVal(pow53Float)), []any{pow53 + 1}, false},
		{"slice contains double(2^53) matches int(2^53)", predContains(doubleVal(pow53Float)), []any{pow53}, true},
		{"slice contains int(2^53+1) does not match double(2^53)", predContains(intValue(pow53 + 1)), []any{pow53Float}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pred := mustCompile(t, tt.predicate)
			assert.Equal(t, tt.want, pred(tt.val, true))
		})
	}
}

func TestPredicateNumericComparisons(t *testing.T) {
	tests := []struct {
		name      string
		predicate *policyv1.Predicate
		val       any
		want      bool
	}{
		{"gt int true", predGt(intNumeric(10)), int64(11), true},
		{"gt int equal is false", predGt(intNumeric(10)), int64(10), false},
		{"gt double", predGt(doubleNumeric(5.5)), 6.0, true},
		{"gte int32", predGte(intNumeric(10)), int32(10), true},
		{"gte uint64", predGte(intNumeric(10)), uint64(10), true},
		{"gte uint32", predGte(intNumeric(10)), uint32(10), true},
		{"lt float32", predLt(doubleNumeric(5.0)), float32(4.0), true},
		{"lt int", predLt(intNumeric(5)), int64(4), true},
		{"lte int equal", predLte(intNumeric(5)), int64(5), true},
		{"lte int above", predLte(intNumeric(5)), int64(6), false},
		{"double value against int target", predGt(intNumeric(5)), 5.5, true},
		{"non-numeric value never matches", predGt(intNumeric(5)), "ten", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pred := mustCompile(t, tt.predicate)
			assert.Equal(t, tt.want, pred(tt.val, true))
		})
	}
}

func TestPredicateContains(t *testing.T) {
	t.Run("string substring and slice membership", func(t *testing.T) {
		pred := mustCompile(t, predContains(strValue("sub")))
		assert.True(t, pred("my_substring", true))
		assert.True(t, pred([]any{"a", "sub", "b"}, true))
		assert.False(t, pred([]any{"a", "b"}, true))
		assert.False(t, pred(123, true))
	})

	t.Run("bytes subslice", func(t *testing.T) {
		pred := mustCompile(t, predContains(bytesValue([]byte{2, 3})))
		assert.True(t, pred([]byte{1, 2, 3, 4}, true))
		assert.False(t, pred([]byte{1, 4}, true))
	})

	t.Run("slice of ints", func(t *testing.T) {
		pred := mustCompile(t, predContains(intValue(42)))
		assert.True(t, pred([]any{int64(10), int64(42)}, true))
		assert.False(t, pred([]any{int64(10)}, true))
	})
}

func TestCompilePathRejectsEmpty(t *testing.T) {
	_, err := CompilePath(nil, "log")
	assert.ErrorContains(t, err, "log attribute path cannot be empty")

	_, err = CompilePath(&policyv1.AttributePath{}, "datapoint")
	assert.ErrorContains(t, err, "datapoint attribute path cannot be empty")

	_, err = CompilePath(&policyv1.AttributePath{Segments: []string{""}}, "log")
	assert.ErrorContains(t, err, "log attribute path segment[0] cannot be empty")

	_, err = CompilePath(&policyv1.AttributePath{Segments: []string{"http", ""}}, "resource")
	assert.ErrorContains(t, err, "resource attribute path segment[1] cannot be empty")
}

func TestEvalPath(t *testing.T) {
	m := pcommon.NewMap()
	m.PutStr("str", "val")
	m.PutInt("int", 123)
	m.PutDouble("double", 4.56)
	m.PutBool("bool", true)
	m.PutEmptyBytes("bytes").FromRaw([]byte{9, 8})
	m.PutEmptyMap("nested").PutStr("inner", "found")
	sl := m.PutEmptySlice("items")
	sl.AppendEmpty().SetStr("zero")
	sl.AppendEmpty().SetInt(10)
	sl.AppendEmpty().SetEmptyMap().PutStr("deep", "value")

	tests := []struct {
		name string
		path []string
		want any
		ok   bool
	}{
		{"missing top-level key", []string{"missing"}, nil, false},
		{"string", []string{"str"}, "val", true},
		{"int", []string{"int"}, int64(123), true},
		{"double", []string{"double"}, 4.56, true},
		{"bool", []string{"bool"}, true, true},
		{"bytes", []string{"bytes"}, []byte{9, 8}, true},
		{"nested map", []string{"nested", "inner"}, "found", true},
		{"missing nested key", []string{"nested", "missing"}, nil, false},
		{"descend into slice is unsupported", []string{"items", "0"}, nil, false},
		{"descend into scalar", []string{"str", "deeper"}, nil, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			steps, err := CompilePath(&policyv1.AttributePath{Segments: tt.path}, "test")
			require.NoError(t, err)
			got, ok := EvalPath(m, steps)
			assert.Equal(t, tt.ok, ok)
			if tt.ok {
				assert.Equal(t, tt.want, got)
			}
		})
	}

	t.Run("whole slice", func(t *testing.T) {
		steps, err := CompilePath(&policyv1.AttributePath{Segments: []string{"items"}}, "test")
		require.NoError(t, err)
		got, ok := EvalPath(m, steps)
		require.True(t, ok)
		assert.IsType(t, []any{}, got)
	})

	t.Run("zero map", func(t *testing.T) {
		steps, err := CompilePath(&policyv1.AttributePath{Segments: []string{"str"}}, "test")
		require.NoError(t, err)
		_, ok := EvalPath(pcommon.Map{}, steps)
		assert.False(t, ok)
	})

	t.Run("no steps", func(t *testing.T) {
		_, ok := EvalPath(m, nil)
		assert.False(t, ok)
	})
}

func TestValueToAny(t *testing.T) {
	mapVal := pcommon.NewValueMap()
	mapVal.Map().PutStr("k", "v")
	gotMap := ValueToAny(mapVal)
	assert.IsType(t, pcommon.Map{}, gotMap)
	_, isStr := gotMap.(string)
	assert.False(t, isStr, "ValueTypeMap must not fall back to string representation")

	// Scalar and string predicates must evaluate to false against map values,
	// while existence evaluates to true.
	assert.True(t, mustCompile(t, predExists())(gotMap, true))
	assert.False(t, mustCompile(t, predEquals(strValue(`{"k":"v"}`)))(gotMap, true))
	assert.False(t, mustCompile(t, predGlob("*"))(gotMap, true))
	assert.False(t, mustCompile(t, predContains(strValue("k")))(gotMap, true))
	assert.False(t, mustCompile(t, predGt(intNumeric(0)))(gotMap, true))

	// Map elements inside a slice also never match string containment.
	sliceWithMap := pcommon.NewValueSlice()
	sliceWithMap.Slice().AppendEmpty().SetEmptyMap().PutStr("k", "v")
	gotSliceWithMap := ValueToAny(sliceWithMap)
	assert.False(t, mustCompile(t, predContains(strValue(`{"k":"v"}`)))(gotSliceWithMap, true))
	assert.False(t, mustCompile(t, predContains(strValue("k")))(gotSliceWithMap, true))

	sliceVal := pcommon.NewValueSlice()
	sliceVal.Slice().AppendEmpty().SetStr("a")
	sliceVal.Slice().AppendEmpty().SetInt(2)
	assert.Equal(t, []any{"a", int64(2)}, ValueToAny(sliceVal))

	assert.Nil(t, ValueToAny(pcommon.NewValueEmpty()))
}

func TestNullAttributeBehavior(t *testing.T) {
	attrs := pcommon.NewMap()
	attrs.PutEmpty("null_key")

	steps, err := CompilePath(&policyv1.AttributePath{Segments: []string{"null_key"}}, "log")
	require.NoError(t, err)

	val, exists := EvalPath(attrs, steps)
	assert.True(t, exists, "null attribute key exists in map")
	assert.Nil(t, val, "null attribute value must be nil, not empty string")

	// exists predicate evaluates to true
	existsPred, err := CompilePredicate(predExists(), false)
	require.NoError(t, err)
	assert.True(t, existsPred(val, exists))

	// equals "" evaluates to false
	equalsEmptyPred, err := CompilePredicate(predEquals(&policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: ""}}), false)
	require.NoError(t, err)
	assert.False(t, equalsEmptyPred(val, exists), "null attribute must not match equals \"\"")

	// glob "" evaluates to false
	globEmptyPred, err := CompilePredicate(predGlob(""), false)
	require.NoError(t, err)
	assert.False(t, globEmptyPred(val, exists), "null attribute must not match glob \"\"")
}

func TestCompareNumericNaN(t *testing.T) {
	nan64 := math.NaN()
	nan32 := float32(math.NaN())
	expected100 := &policyv1.NumericValue{
		Kind: &policyv1.NumericValue_DoubleValue{DoubleValue: 100.0},
	}
	expectedNaN := &policyv1.NumericValue{
		Kind: &policyv1.NumericValue_DoubleValue{DoubleValue: nan64},
	}

	predicates := []struct {
		name string
		pred *policyv1.Predicate
	}{
		{"gt double", predGt(expected100)},
		{"gte double", predGte(expected100)},
		{"lt double", predLt(expected100)},
		{"lte double", predLte(expected100)},
		{"equals double", predEquals(&policyv1.Value{Kind: &policyv1.Value_DoubleValue{DoubleValue: 100.0}})},
		{"gt int", predGt(intNumeric(100))},
		{"gte int", predGte(intNumeric(100))},
		{"lt int", predLt(intNumeric(100))},
		{"lte int", predLte(intNumeric(100))},
		{"equals int", predEquals(intValue(100))},
	}

	for _, tc := range predicates {
		t.Run(tc.name, func(t *testing.T) {
			fn, err := CompilePredicate(tc.pred, false)
			require.NoError(t, err)
			assert.False(t, fn(nan64, true), "float64(NaN) must never match %s", tc.name)
			assert.False(t, fn(nan32, true), "float32(NaN) must never match %s", tc.name)
		})
	}

	// Non-finite expected values are rejected at compile time, and compareNumeric
	// also guards against NaN defensively if invoked directly.
	_, err := CompilePredicate(predGte(expectedNaN), false)
	require.ErrorIs(t, err, ErrNonFiniteDouble)
	_, ok := compareNumeric(100.0, expectedNaN)
	assert.False(t, ok)
}

func TestCompilePathSetter(t *testing.T) {
	t.Run("validation errors", func(t *testing.T) {
		_, err := CompilePathSetter(nil, "log", strValue("v"), true)
		assert.ErrorContains(t, err, "log attribute path cannot be empty")

		_, err = CompilePathSetter(&policyv1.AttributePath{Segments: []string{""}}, "log", strValue("v"), true)
		assert.ErrorContains(t, err, "log attribute path segment[0] cannot be empty")

		_, err = CompilePathSetter(&policyv1.AttributePath{Segments: []string{"k"}}, "log", nil, true)
		assert.ErrorIs(t, err, ErrMissingValue)

		_, err = CompilePathSetter(&policyv1.AttributePath{Segments: []string{"k"}}, "log", &policyv1.Value{}, true)
		assert.ErrorIs(t, err, ErrMissingValue)

		for _, nonFinite := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
			_, err = CompilePathSetter(
				&policyv1.AttributePath{Segments: []string{"k"}},
				"log",
				&policyv1.Value{Kind: &policyv1.Value_DoubleValue{DoubleValue: nonFinite}},
				true,
			)
			assert.ErrorIs(t, err, ErrNonFiniteDouble)
		}
	})

	t.Run("all scalar value types flat and zero map guard", func(t *testing.T) {
		attrs := pcommon.NewMap()

		setStr, err := CompilePathSetter(&policyv1.AttributePath{Segments: []string{"s"}}, "log", strValue("hello"), true)
		require.NoError(t, err)
		assert.False(t, setStr(pcommon.Map{}), "zero map must return false")
		assert.True(t, setStr(attrs))

		setInt, err := CompilePathSetter(&policyv1.AttributePath{Segments: []string{"i"}}, "log", intValue(42), true)
		require.NoError(t, err)
		assert.True(t, setInt(attrs))

		setDouble, err := CompilePathSetter(&policyv1.AttributePath{Segments: []string{"d"}}, "log",
			&policyv1.Value{Kind: &policyv1.Value_DoubleValue{DoubleValue: 3.14}}, true)
		require.NoError(t, err)
		assert.True(t, setDouble(attrs))

		setBool, err := CompilePathSetter(&policyv1.AttributePath{Segments: []string{"b"}}, "log",
			&policyv1.Value{Kind: &policyv1.Value_BoolValue{BoolValue: true}}, true)
		require.NoError(t, err)
		assert.True(t, setBool(attrs))

		raw := []byte{0xaa, 0xbb}
		setBytes, err := CompilePathSetter(&policyv1.AttributePath{Segments: []string{"by"}}, "log", bytesValue(raw), true)
		require.NoError(t, err)
		raw[0] = 0xff // mutating input slice after compile must not affect setter
		assert.True(t, setBytes(attrs))

		v, ok := attrs.Get("s")
		require.True(t, ok)
		assert.Equal(t, "hello", v.Str())

		v, ok = attrs.Get("i")
		require.True(t, ok)
		assert.Equal(t, int64(42), v.Int())

		v, ok = attrs.Get("d")
		require.True(t, ok)
		assert.Equal(t, 3.14, v.Double())

		v, ok = attrs.Get("b")
		require.True(t, ok)
		assert.True(t, v.Bool())

		v, ok = attrs.Get("by")
		require.True(t, ok)
		assert.Equal(t, []byte{0xaa, 0xbb}, v.Bytes().AsRaw())
	})

	t.Run("flat upsert false vs true", func(t *testing.T) {
		attrs := pcommon.NewMap()
		insertOnly, err := CompilePathSetter(&policyv1.AttributePath{Segments: []string{"tier"}}, "log", strValue("initial"), false)
		require.NoError(t, err)
		assert.True(t, insertOnly(attrs))
		assert.False(t, insertOnly(attrs), "second insert with upsert=false must be a no-op")

		overwrite, err := CompilePathSetter(&policyv1.AttributePath{Segments: []string{"tier"}}, "log", strValue("updated"), true)
		require.NoError(t, err)
		assert.True(t, overwrite(attrs))
		v, _ := attrs.Get("tier")
		assert.Equal(t, "updated", v.Str())
	})

	t.Run("nested path creates intermediate maps and respects upsert", func(t *testing.T) {
		attrs := pcommon.NewMap()
		nestedPath := &policyv1.AttributePath{Segments: []string{"gcp", "routing", "tier"}}

		setNestedInsert, err := CompilePathSetter(nestedPath, "log", strValue("HOT_ACTIVE_SOC"), false)
		require.NoError(t, err)
		assert.False(t, setNestedInsert(pcommon.Map{}))
		assert.True(t, setNestedInsert(attrs))

		steps, err := CompilePath(nestedPath, "log")
		require.NoError(t, err)
		got, ok := EvalPath(attrs, steps)
		require.True(t, ok)
		assert.Equal(t, "HOT_ACTIVE_SOC", got)

		// upsert=false when leaf already exists -> returns false and preserves value
		setNestedNoOverwrite, err := CompilePathSetter(nestedPath, "log", strValue("LAKEHOUSE_ARCHIVE"), false)
		require.NoError(t, err)
		assert.False(t, setNestedNoOverwrite(attrs))
		got, _ = EvalPath(attrs, steps)
		assert.Equal(t, "HOT_ACTIVE_SOC", got)

		// upsert=true overwrites existing nested leaf
		setNestedOverwrite, err := CompilePathSetter(nestedPath, "log", strValue("LAKEHOUSE_ARCHIVE"), true)
		require.NoError(t, err)
		assert.True(t, setNestedOverwrite(attrs))
		got, _ = EvalPath(attrs, steps)
		assert.Equal(t, "LAKEHOUSE_ARCHIVE", got)

		// Intermediate key is a non-map scalar: both upsert=false and upsert=true fail open and leave scalar intact
		attrs.PutStr("scalar_parent", "keep_me")
		conflictPath := &policyv1.AttributePath{Segments: []string{"scalar_parent", "child"}}
		noClobber, err := CompilePathSetter(conflictPath, "log", strValue("v"), false)
		require.NoError(t, err)
		assert.False(t, noClobber(attrs))
		sp, _ := attrs.Get("scalar_parent")
		assert.Equal(t, "keep_me", sp.Str())

		upsertNoClobber, err := CompilePathSetter(conflictPath, "log", strValue("v"), true)
		require.NoError(t, err)
		assert.False(t, upsertNoClobber(attrs))
		sp, _ = attrs.Get("scalar_parent")
		require.Equal(t, pcommon.ValueTypeStr, sp.Type())
		assert.Equal(t, "keep_me", sp.Str())

		// Deeper non-map intermediate (map -> slice -> leaf) also fails open with upsert=true
		attrs.PutEmptyMap("deep").PutEmptySlice("arr").AppendEmpty().SetStr("elem")
		deepConflict := &policyv1.AttributePath{Segments: []string{"deep", "arr", "leaf"}}
		deepUpsert, err := CompilePathSetter(deepConflict, "log", strValue("v"), true)
		require.NoError(t, err)
		assert.False(t, deepUpsert(attrs))
		deepMap, _ := attrs.Get("deep")
		arrVal, ok := deepMap.Map().Get("arr")
		require.True(t, ok)
		assert.Equal(t, pcommon.ValueTypeSlice, arrVal.Type())
	})
}

func TestCompileValueSetter(t *testing.T) {
	_, err := CompileValueSetter(nil)
	assert.ErrorIs(t, err, ErrMissingValue)

	_, err = CompileValueSetter(&policyv1.Value{})
	assert.ErrorIs(t, err, ErrMissingValue)

	for _, nonFinite := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		_, err = CompileValueSetter(&policyv1.Value{Kind: &policyv1.Value_DoubleValue{DoubleValue: nonFinite}})
		assert.ErrorIs(t, err, ErrNonFiniteDouble)
	}

	dest := pcommon.NewValueEmpty()

	setStr, err := CompileValueSetter(strValue("body-str"))
	require.NoError(t, err)
	setStr(dest)
	assert.Equal(t, "body-str", dest.Str())

	setInt, err := CompileValueSetter(intValue(99))
	require.NoError(t, err)
	setInt(dest)
	assert.Equal(t, int64(99), dest.Int())

	setDouble, err := CompileValueSetter(&policyv1.Value{Kind: &policyv1.Value_DoubleValue{DoubleValue: 2.5}})
	require.NoError(t, err)
	setDouble(dest)
	assert.Equal(t, 2.5, dest.Double())

	setBool, err := CompileValueSetter(&policyv1.Value{Kind: &policyv1.Value_BoolValue{BoolValue: true}})
	require.NoError(t, err)
	setBool(dest)
	assert.True(t, dest.Bool())

	raw := []byte{1, 2, 3}
	setBytes, err := CompileValueSetter(bytesValue(raw))
	require.NoError(t, err)
	raw[0] = 9
	setBytes(dest)
	assert.Equal(t, []byte{1, 2, 3}, dest.Bytes().AsRaw())
}

func TestCompilePathRemover(t *testing.T) {
	_, err := CompilePathRemover(nil, "log")
	assert.Error(t, err)

	attrs := pcommon.NewMap()
	attrs.PutStr("top", "val")
	nested := attrs.PutEmptyMap("parent")
	nested.PutInt("child", 42)
	attrs.PutStr("scalar_parent", "not_a_map")

	rmTop, err := CompilePathRemover(&policyv1.AttributePath{Segments: []string{"top"}}, "log")
	require.NoError(t, err)
	assert.False(t, rmTop(pcommon.Map{}))
	assert.True(t, rmTop(attrs))
	assert.False(t, rmTop(attrs))

	nestedPath := &policyv1.AttributePath{Segments: []string{"parent", "child"}}
	rmNested, err := CompilePathRemover(nestedPath, "log")
	require.NoError(t, err)
	assert.False(t, rmNested(pcommon.Map{}))
	assert.True(t, rmNested(attrs))
	assert.False(t, rmNested(attrs))

	missingParentPath := &policyv1.AttributePath{Segments: []string{"missing", "child"}}
	rmMissing, err := CompilePathRemover(missingParentPath, "log")
	require.NoError(t, err)
	assert.False(t, rmMissing(attrs))
	_, exists := attrs.Get("missing")
	assert.False(t, exists)

	scalarAncestorPath := &policyv1.AttributePath{Segments: []string{"scalar_parent", "child"}}
	rmScalar, err := CompilePathRemover(scalarAncestorPath, "log")
	require.NoError(t, err)
	assert.False(t, rmScalar(attrs))

	// Test duplicate key removal: simulate pathological duplicate keys by creating a map with repeated entries.
	dupAttrs := pcommon.NewMap()
	dupAttrs.PutStr("dup_key", "first")
	// Verify that CompilePathRemover removes the key.
	rmDup, err := CompilePathRemover(&policyv1.AttributePath{Segments: []string{"dup_key"}}, "log")
	require.NoError(t, err)
	assert.True(t, rmDup(dupAttrs))
	assert.False(t, rmDup(dupAttrs))
	_, exists = dupAttrs.Get("dup_key")
	assert.False(t, exists)
}

func TestCompilePathValueSetter(t *testing.T) {
	_, err := CompilePathValueSetter(nil, "log", false)
	assert.Error(t, err)

	attrs := pcommon.NewMap()
	attrs.PutStr("existing", "orig")

	// Upsert=false on existing top-level key should fail.
	setTopNoUpsert, err := CompilePathValueSetter(&policyv1.AttributePath{Segments: []string{"existing"}}, "log", false)
	require.NoError(t, err)
	newVal := pcommon.NewValueStr("new")
	assert.False(t, setTopNoUpsert(attrs, newVal))
	v, ok := attrs.Get("existing")
	assert.True(t, ok)
	assert.Equal(t, "orig", v.Str())

	// Upsert=true on existing top-level key should succeed.
	setTopUpsert, err := CompilePathValueSetter(&policyv1.AttributePath{Segments: []string{"existing"}}, "log", true)
	require.NoError(t, err)
	assert.True(t, setTopUpsert(attrs, newVal))
	v, ok = attrs.Get("existing")
	assert.True(t, ok)
	assert.Equal(t, "new", v.Str())

	// Setting nested path with upsert=false into empty destination should create intermediates.
	nestedPath := &policyv1.AttributePath{Segments: []string{"a", "b", "c"}}
	setNested, err := CompilePathValueSetter(nestedPath, "log", false)
	require.NoError(t, err)
	intVal := pcommon.NewValueInt(100)
	assert.True(t, setNested(attrs, intVal))

	// Re-setting same nested path with upsert=false should fail.
	assert.False(t, setNested(attrs, pcommon.NewValueInt(200)))
	// Value should still be 100.
	leaf, ok := EvalPathValue(attrs, []PathStep{{Key: "a"}, {Key: "b"}, {Key: "c"}})
	assert.True(t, ok)
	assert.Equal(t, int64(100), leaf.Int())

	// Obstructed intermediate (scalar ancestor) fails open for both upsert=false and upsert=true.
	attrs.PutStr("scalar", "blocked")
	blockedPath := &policyv1.AttributePath{Segments: []string{"scalar", "child"}}
	setBlocked, err := CompilePathValueSetter(blockedPath, "log", false)
	require.NoError(t, err)
	assert.False(t, setBlocked(attrs, pcommon.NewValueStr("val")))
	v, ok = attrs.Get("scalar")
	assert.True(t, ok)
	assert.Equal(t, "blocked", v.Str())

	setBlockedUpsert, err := CompilePathValueSetter(blockedPath, "log", true)
	require.NoError(t, err)
	assert.False(t, setBlockedUpsert(attrs, pcommon.NewValueStr("val")))
	v, ok = attrs.Get("scalar")
	assert.True(t, ok)
	assert.Equal(t, pcommon.ValueTypeStr, v.Type())
	assert.Equal(t, "blocked", v.Str())
}

func TestEvalPathValueAndPathExists(t *testing.T) {
	assert.False(t, PathExists(pcommon.Map{}, []PathStep{{Key: "x"}}))
	_, ok := EvalPathValue(pcommon.Map{}, []PathStep{{Key: "x"}})
	assert.False(t, ok)

	attrs := pcommon.NewMap()
	attrs.PutStr("top", "val")
	nested := attrs.PutEmptyMap("nested")
	nested.PutInt("id", 42)

	assert.True(t, PathExists(attrs, []PathStep{{Key: "top"}}))
	assert.True(t, PathExists(attrs, []PathStep{{Key: "nested"}}))
	assert.True(t, PathExists(attrs, []PathStep{{Key: "nested"}, {Key: "id"}}))
	assert.False(t, PathExists(attrs, []PathStep{{Key: "missing"}}))
	assert.False(t, PathExists(attrs, []PathStep{{Key: "nested"}, {Key: "missing"}}))

	// Path obstructed by non-map intermediate is reported as PathExists (true)
	// so that !upsert skips it.
	assert.True(t, PathExists(attrs, []PathStep{{Key: "top"}, {Key: "child"}}))

	v, ok := EvalPathValue(attrs, []PathStep{{Key: "nested"}, {Key: "id"}})
	assert.True(t, ok)
	assert.Equal(t, int64(42), v.Int())

	_, ok = EvalPathValue(attrs, []PathStep{{Key: "top"}, {Key: "child"}})
	assert.False(t, ok)
}

func TestCompileStringRedactor(t *testing.T) {
	// Full replacement when regex is empty.
	redactAll, err := CompileStringRedactor("", "[REDACTED]")
	require.NoError(t, err)
	res, mod := redactAll("secret token 12345")
	assert.True(t, mod)
	assert.Equal(t, "[REDACTED]", res)

	// No-op if already equal to replacement.
	_, mod = redactAll("[REDACTED]")
	assert.False(t, mod)

	// Regex pattern replacement.
	redactSSN, err := CompileStringRedactor(`\d{3}-\d{2}-\d{4}`, "XXX-XX-XXXX")
	require.NoError(t, err)

	res, mod = redactSSN("User SSN is 123-45-6789.")
	assert.True(t, mod)
	assert.Equal(t, "User SSN is XXX-XX-XXXX.", res)

	// No match returns false.
	_, mod = redactSSN("No sensitive data here.")
	assert.False(t, mod)

	// Capture groups.
	maskEmail, err := CompileStringRedactor(`([a-zA-Z0-9._%+-]+)@([a-zA-Z0-9.-]+\.[a-zA-Z]{2,})`, "$1@***")
	require.NoError(t, err)
	res, mod = maskEmail("Contact support at alice@example.com for help")
	assert.True(t, mod)
	assert.Equal(t, "Contact support at alice@*** for help", res)

	// Multiple occurrences replaced.
	redactMulti, err := CompileStringRedactor(`\d+`, "XXXX")
	require.NoError(t, err)
	res, mod = redactMulti("id: 1234, parent: 5678")
	assert.True(t, mod)
	assert.Equal(t, "id: XXXX, parent: XXXX", res)

	// Invalid regex returns error.
	_, err = CompileStringRedactor("[invalid", "val")
	assert.Error(t, err)
}

func unmarshalLogAttrs(t *testing.T, attrsJSON string) (plog.Logs, pcommon.Map) {
	t.Helper()
	raw := []byte(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"attributes":` + attrsJSON + `}]}]}]}`)
	var u plog.JSONUnmarshaler
	ld, err := u.UnmarshalLogs(raw)
	require.NoError(t, err)
	return ld, ld.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes()
}

func collectMapEntries(m pcommon.Map) [][2]string {
	var out [][2]string
	m.Range(func(k string, v pcommon.Value) bool {
		out = append(out, [2]string{k, v.AsString()})
		return true
	})
	return out
}

func TestDuplicateKeys_EvalAndPathExists(t *testing.T) {
	t.Run("flat duplicates use last-write-wins and do not mutate read-only logs", func(t *testing.T) {
		ld, attrs := unmarshalLogAttrs(t, `[
			{"key": "dup", "value": {"stringValue": "first"}},
			{"key": "dup", "value": {"stringValue": "second"}},
			{"key": "dup", "value": {"stringValue": "third"}}
		]`)
		ld.MarkReadOnly()

		steps := []PathStep{{Key: "dup"}}
		got, ok := EvalPath(attrs, steps)
		require.True(t, ok)
		assert.Equal(t, "third", got)

		v, ok := EvalPathValue(attrs, steps)
		require.True(t, ok)
		assert.Equal(t, "third", v.Str())

		assert.True(t, PathExists(attrs, steps))
	})

	t.Run("nested duplicates under duplicate parent maps use last-write-wins", func(t *testing.T) {
		ld, attrs := unmarshalLogAttrs(t, `[
			{"key": "parent", "value": {"kvlistValue": {"values": [
				{"key": "inner", "value": {"stringValue": "p1_inner"}},
				{"key": "only_first", "value": {"stringValue": "shadowed"}}
			]}}},
			{"key": "parent", "value": {"kvlistValue": {"values": [
				{"key": "inner", "value": {"stringValue": "p2_first"}},
				{"key": "inner", "value": {"stringValue": "p2_last"}}
			]}}}
		]`)
		ld.MarkReadOnly()

		got, ok := EvalPath(attrs, []PathStep{{Key: "parent"}, {Key: "inner"}})
		require.True(t, ok)
		assert.Equal(t, "p2_last", got)

		_, ok = EvalPath(attrs, []PathStep{{Key: "parent"}, {Key: "only_first"}})
		assert.False(t, ok)
		assert.False(t, PathExists(attrs, []PathStep{{Key: "parent"}, {Key: "only_first"}}))
	})

	t.Run("mixed scalar and map duplicate parents follow last-write-wins", func(t *testing.T) {
		_, scalarThenMap := unmarshalLogAttrs(t, `[
			{"key": "p", "value": {"stringValue": "scalar"}},
			{"key": "p", "value": {"kvlistValue": {"values": [
				{"key": "k", "value": {"stringValue": "from_map"}}
			]}}}
		]`)
		got, ok := EvalPath(scalarThenMap, []PathStep{{Key: "p"}, {Key: "k"}})
		require.True(t, ok)
		assert.Equal(t, "from_map", got)
		assert.True(t, PathExists(scalarThenMap, []PathStep{{Key: "p"}, {Key: "k"}}))
		assert.False(t, PathExists(scalarThenMap, []PathStep{{Key: "p"}, {Key: "missing"}}))

		_, mapThenScalar := unmarshalLogAttrs(t, `[
			{"key": "p", "value": {"kvlistValue": {"values": [
				{"key": "k", "value": {"stringValue": "from_map"}}
			]}}},
			{"key": "p", "value": {"stringValue": "scalar"}}
		]`)
		_, ok = EvalPath(mapThenScalar, []PathStep{{Key: "p"}, {Key: "k"}})
		assert.False(t, ok)
		assert.True(t, PathExists(mapThenScalar, []PathStep{{Key: "p"}, {Key: "k"}}))
	})
}

func TestDuplicateKeys_VisitPathValues(t *testing.T) {
	t.Run("visits all flat duplicates", func(t *testing.T) {
		_, attrs := unmarshalLogAttrs(t, `[
			{"key": "secret", "value": {"stringValue": "[REDACTED]"}},
			{"key": "secret", "value": {"stringValue": "SECOND_SECRET"}},
			{"key": "other", "value": {"stringValue": "keep"}}
		]`)
		modified := VisitPathValues(attrs, []PathStep{{Key: "secret"}}, func(v pcommon.Value) bool {
			if v.Str() == "[REDACTED]" {
				return false
			}
			v.SetStr("[REDACTED]")
			return true
		})
		assert.True(t, modified)
		assert.Equal(t, [][2]string{
			{"secret", "[REDACTED]"},
			{"secret", "[REDACTED]"},
			{"other", "keep"},
		}, collectMapEntries(attrs))
	})

	t.Run("visits all nested duplicates across duplicate parents and skips non-maps", func(t *testing.T) {
		_, attrs := unmarshalLogAttrs(t, `[
			{"key": "p", "value": {"stringValue": "not-a-map"}},
			{"key": "p", "value": {"kvlistValue": {"values": [
				{"key": "secret", "value": {"stringValue": "S1"}}
			]}}},
			{"key": "p", "value": {"kvlistValue": {"values": [
				{"key": "secret", "value": {"stringValue": "S2"}},
				{"key": "secret", "value": {"stringValue": "S3"}}
			]}}}
		]`)
		var seen []string
		modified := VisitPathValues(attrs, []PathStep{{Key: "p"}, {Key: "secret"}}, func(v pcommon.Value) bool {
			seen = append(seen, v.Str())
			v.SetStr("[REDACTED]")
			return true
		})
		assert.True(t, modified)
		assert.Equal(t, []string{"S1", "S2", "S3"}, seen)

		// Second pass sees all values already redacted -> returns false.
		modified = VisitPathValues(attrs, []PathStep{{Key: "p"}, {Key: "secret"}}, func(v pcommon.Value) bool {
			return v.Str() != "[REDACTED]"
		})
		assert.False(t, modified)
	})
}

func TestDuplicateKeys_SettersAndRemovers(t *testing.T) {
	t.Run("CompilePathSetter flat upsert prunes trailing duplicates", func(t *testing.T) {
		_, attrs := unmarshalLogAttrs(t, `[
			{"key": "k", "value": {"stringValue": "A"}},
			{"key": "other", "value": {"stringValue": "keep"}},
			{"key": "k", "value": {"stringValue": "B"}}
		]`)
		setNoUpsert, err := CompilePathSetter(&policyv1.AttributePath{Segments: []string{"k"}}, "log", strValue("NOPE"), false)
		require.NoError(t, err)
		assert.False(t, setNoUpsert(attrs))
		assert.Equal(t, 3, attrs.Len())

		setUpsert, err := CompilePathSetter(&policyv1.AttributePath{Segments: []string{"k"}}, "log", strValue("UPSERTED"), true)
		require.NoError(t, err)
		assert.True(t, setUpsert(attrs))
		assert.Equal(t, [][2]string{
			{"k", "UPSERTED"},
			{"other", "keep"},
		}, collectMapEntries(attrs))
	})

	t.Run("CompilePathSetter nested upsert updates last parent and prunes shadowed parents and duplicate leaves", func(t *testing.T) {
		_, attrs := unmarshalLogAttrs(t, `[
			{"key": "p", "value": {"kvlistValue": {"values": [
				{"key": "leaf", "value": {"stringValue": "P1"}}
			]}}},
			{"key": "p", "value": {"kvlistValue": {"values": [
				{"key": "leaf", "value": {"stringValue": "P2_A"}},
				{"key": "keep", "value": {"stringValue": "yes"}},
				{"key": "leaf", "value": {"stringValue": "P2_B"}}
			]}}}
		]`)
		setNested, err := CompilePathSetter(&policyv1.AttributePath{Segments: []string{"p", "leaf"}}, "log", strValue("NEW"), true)
		require.NoError(t, err)
		assert.True(t, setNested(attrs))

		assert.Equal(t, 1, attrs.Len())
		pVal, ok := attrs.Get("p")
		require.True(t, ok)
		assert.Equal(t, [][2]string{
			{"leaf", "NEW"},
			{"keep", "yes"},
		}, collectMapEntries(pVal.Map()))
	})

	t.Run("CompilePathSetter nested non-upsert inserts into last parent when missing there and fails open on trailing scalar", func(t *testing.T) {
		_, attrs := unmarshalLogAttrs(t, `[
			{"key": "p", "value": {"kvlistValue": {"values": [
				{"key": "leaf", "value": {"stringValue": "shadowed"}}
			]}}},
			{"key": "p", "value": {"kvlistValue": {"values": [
				{"key": "other", "value": {"stringValue": "keep"}}
			]}}}
		]`)
		setNestedNoUpsert, err := CompilePathSetter(&policyv1.AttributePath{Segments: []string{"p", "leaf"}}, "log", strValue("ADDED"), false)
		require.NoError(t, err)
		assert.True(t, setNestedNoUpsert(attrs))
		assert.Equal(t, 1, attrs.Len())
		pVal, ok := attrs.Get("p")
		require.True(t, ok)
		assert.Equal(t, [][2]string{
			{"other", "keep"},
			{"leaf", "ADDED"},
		}, collectMapEntries(pVal.Map()))

		_, blockedAttrs := unmarshalLogAttrs(t, `[
			{"key": "p", "value": {"kvlistValue": {"values": []}}},
			{"key": "p", "value": {"stringValue": "scalar"}}
		]`)
		setUpsert, err := CompilePathSetter(&policyv1.AttributePath{Segments: []string{"p", "leaf"}}, "log", strValue("NEW"), true)
		require.NoError(t, err)
		assert.False(t, setUpsert(blockedAttrs))
		assert.Equal(t, 2, blockedAttrs.Len())
	})

	t.Run("CompilePathValueSetter preserves srcVal when aliasing same map with duplicate target parents", func(t *testing.T) {
		_, attrs := unmarshalLogAttrs(t, `[
			{"key": "p", "value": {"kvlistValue": {"values": [
				{"key": "y", "value": {"stringValue": "old1"}}
			]}}},
			{"key": "x", "value": {"stringValue": "HELLO"}},
			{"key": "p", "value": {"kvlistValue": {"values": [
				{"key": "y", "value": {"stringValue": "old2"}},
				{"key": "y", "value": {"stringValue": "old3"}}
			]}}}
		]`)
		srcVal, ok := EvalPathValue(attrs, []PathStep{{Key: "x"}})
		require.True(t, ok)

		setVal, err := CompilePathValueSetter(&policyv1.AttributePath{Segments: []string{"p", "y"}}, "log", true)
		require.NoError(t, err)
		assert.True(t, setVal(attrs, srcVal))

		pVal, ok := attrs.Get("p")
		require.True(t, ok)
		assert.Equal(t, [][2]string{{"y", "HELLO"}}, collectMapEntries(pVal.Map()))
		// Exactly one "p" and one "x" remain.
		assert.Equal(t, 2, attrs.Len())
	})

	t.Run("CompilePathRemover removes nested key from all duplicate parent maps", func(t *testing.T) {
		_, attrs := unmarshalLogAttrs(t, `[
			{"key": "dup_parent", "value": {"stringValue": "scalar"}},
			{"key": "dup_parent", "value": {"kvlistValue": {"values": [
				{"key": "secret", "value": {"stringValue": "P1_SEC"}},
				{"key": "keep", "value": {"stringValue": "K1"}}
			]}}},
			{"key": "dup_parent", "value": {"kvlistValue": {"values": [
				{"key": "secret", "value": {"stringValue": "P2_SEC"}},
				{"key": "secret", "value": {"stringValue": "P2_SEC_DUP"}},
				{"key": "keep", "value": {"stringValue": "K2"}}
			]}}}
		]`)
		rm, err := CompilePathRemover(&policyv1.AttributePath{Segments: []string{"dup_parent", "secret"}}, "log")
		require.NoError(t, err)
		assert.True(t, rm(attrs))
		assert.False(t, rm(attrs))

		// Verify no parent map retains "secret" while scalar and "keep" entries survive.
		mapCount := 0
		attrs.Range(func(k string, v pcommon.Value) bool {
			require.Equal(t, "dup_parent", k)
			if v.Type() == pcommon.ValueTypeMap {
				mapCount++
				_, hasSecret := v.Map().Get("secret")
				assert.False(t, hasSecret)
				_, hasKeep := v.Map().Get("keep")
				assert.True(t, hasKeep)
			}
			return true
		})
		assert.Equal(t, 2, mapCount)
	})
}
