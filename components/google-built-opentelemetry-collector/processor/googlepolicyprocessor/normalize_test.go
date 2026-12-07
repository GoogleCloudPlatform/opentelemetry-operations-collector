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

package googlepolicyprocessor

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
)

func unmarshalDupAttrs(t *testing.T, attrsJSON string) pcommon.Map {
	t.Helper()
	raw := []byte(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"attributes":` + attrsJSON + `}]}]}]}`)
	var u plog.JSONUnmarshaler
	ld, err := u.UnmarshalLogs(raw)
	require.NoError(t, err)
	return ld.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes()
}

func assertNoDuplicateKeysInMap(t *testing.T, m pcommon.Map) {
	t.Helper()
	seen := make(map[string]struct{}, m.Len())
	m.Range(func(k string, v pcommon.Value) bool {
		_, dup := seen[k]
		assert.False(t, dup, "unexpected duplicate key %q", k)
		seen[k] = struct{}{}
		assertNoDuplicateKeysInValue(t, v)
		return true
	})
}

func assertNoDuplicateKeysInValue(t *testing.T, v pcommon.Value) {
	t.Helper()
	switch v.Type() {
	case pcommon.ValueTypeMap:
		assertNoDuplicateKeysInMap(t, v.Map())
	case pcommon.ValueTypeSlice:
		s := v.Slice()
		for i := 0; i < s.Len(); i++ {
			assertNoDuplicateKeysInValue(t, s.At(i))
		}
	}
}

func TestDeduplicateMap(t *testing.T) {
	t.Run("zero and empty values do not panic", func(t *testing.T) {
		deduplicateMap(pcommon.Map{})
		deduplicateValue(pcommon.Value{})
		deduplicateMap(pcommon.NewMap())
		deduplicateValue(pcommon.NewValueEmpty())
		deduplicateValue(pcommon.NewValueStr("plain"))
	})

	t.Run("single nested map entry deduplicates children", func(t *testing.T) {
		m := unmarshalDupAttrs(t, `[
			{"key": "only", "value": {"kvlistValue": {"values": [
				{"key": "inner", "value": {"stringValue": "first"}},
				{"key": "inner", "value": {"stringValue": "second"}}
			]}}}
		]`)
		deduplicateMap(m)
		assertNoDuplicateKeysInMap(t, m)
		v, ok := m.Get("only")
		require.True(t, ok)
		assert.Equal(t, 1, v.Map().Len())
		inner, ok := v.Map().Get("inner")
		require.True(t, ok)
		assert.Equal(t, "second", inner.Str())
	})

	t.Run("small map keeps last occurrence and preserves non-duplicate entries", func(t *testing.T) {
		m := unmarshalDupAttrs(t, `[
			{"key": "a", "value": {"stringValue": "a1"}},
			{"key": "b", "value": {"stringValue": "b1"}},
			{"key": "a", "value": {"stringValue": "a2"}},
			{"key": "c", "value": {"stringValue": "c1"}},
			{"key": "a", "value": {"stringValue": "a3"}}
		]`)
		deduplicateMap(m)
		assertNoDuplicateKeysInMap(t, m)
		assert.Equal(t, 3, m.Len())
		var got [][2]string
		m.Range(func(k string, v pcommon.Value) bool {
			got = append(got, [2]string{k, v.Str()})
			return true
		})
		assert.Equal(t, [][2]string{
			{"b", "b1"},
			{"c", "c1"},
			{"a", "a3"},
		}, got)
	})

	t.Run("large map exceeding stack capacity keeps last occurrence", func(t *testing.T) {
		var entries []string
		entries = append(entries, `{"key": "dup_head", "value": {"stringValue": "old"}}`)
		for i := 0; i < dedupStackCap+10; i++ {
			entries = append(entries, fmt.Sprintf(`{"key": "k%d", "value": {"intValue": "%d"}}`, i, i))
		}
		entries = append(entries, `{"key": "dup_head", "value": {"stringValue": "new"}}`)
		entries = append(entries, `{"key": "k0", "value": {"intValue": "999"}}`)

		m := unmarshalDupAttrs(t, "["+strings.Join(entries, ",")+"]")
		require.Equal(t, dedupStackCap+13, m.Len())

		deduplicateMap(m)
		assertNoDuplicateKeysInMap(t, m)
		assert.Equal(t, dedupStackCap+11, m.Len())

		vHead, ok := m.Get("dup_head")
		require.True(t, ok)
		assert.Equal(t, "new", vHead.Str())

		vK0, ok := m.Get("k0")
		require.True(t, ok)
		assert.Equal(t, int64(999), vK0.Int())
	})

	t.Run("recursively deduplicates nested maps, maps in slices, and drops shadowed maps", func(t *testing.T) {
		m := unmarshalDupAttrs(t, `[
			{"key": "shadowed", "value": {"kvlistValue": {"values": [
				{"key": "secret", "value": {"stringValue": "leak"}}
			]}}},
			{"key": "shadowed", "value": {"stringValue": "safe"}},
			{"key": "arr", "value": {"arrayValue": {"values": [
				{"kvlistValue": {"values": [
					{"key": "k", "value": {"stringValue": "v1"}},
					{"key": "k", "value": {"stringValue": "v2"}}
				]}},
				{"arrayValue": {"values": [
					{"kvlistValue": {"values": [
						{"key": "deep", "value": {"stringValue": "d1"}},
						{"key": "deep", "value": {"stringValue": "d2"}}
					]}}
				]}}
			]}}}
		]`)
		deduplicateMap(m)
		assertNoDuplicateKeysInMap(t, m)
		assert.Equal(t, 2, m.Len())

		sv, ok := m.Get("shadowed")
		require.True(t, ok)
		assert.Equal(t, pcommon.ValueTypeStr, sv.Type())
		assert.Equal(t, "safe", sv.Str())

		av, ok := m.Get("arr")
		require.True(t, ok)
		elem0 := av.Slice().At(0).Map()
		assert.Equal(t, 1, elem0.Len())
		kVal, ok := elem0.Get("k")
		require.True(t, ok)
		assert.Equal(t, "v2", kVal.Str())

		deepMap := av.Slice().At(1).Slice().At(0).Map()
		assert.Equal(t, 1, deepMap.Len())
		dVal, ok := deepMap.Get("deep")
		require.True(t, ok)
		assert.Equal(t, "d2", dVal.Str())
	})

	t.Run("exact stack boundary unique and duplicate entries", func(t *testing.T) {
		// Exact dedupStackCap (16) unique keys stay untouched.
		var uniqueEntries []string
		for i := 0; i < dedupStackCap; i++ {
			uniqueEntries = append(uniqueEntries, fmt.Sprintf(`{"key": "k%d", "value": {"intValue": "%d"}}`, i, i))
		}
		m16Unique := unmarshalDupAttrs(t, "["+strings.Join(uniqueEntries, ",")+"]")
		require.Equal(t, dedupStackCap, m16Unique.Len())
		deduplicateMap(m16Unique)
		assertNoDuplicateKeysInMap(t, m16Unique)
		assert.Equal(t, dedupStackCap, m16Unique.Len())

		// Exact dedupStackCap (16) with duplicate at last index (15) keeps last value.
		dupEntries := append(append([]string(nil), uniqueEntries[:dedupStackCap-1]...), `{"key": "k0", "value": {"intValue": "999"}}`)
		m16Dup := unmarshalDupAttrs(t, "["+strings.Join(dupEntries, ",")+"]")
		require.Equal(t, dedupStackCap, m16Dup.Len())
		deduplicateMap(m16Dup)
		assertNoDuplicateKeysInMap(t, m16Dup)
		assert.Equal(t, dedupStackCap-1, m16Dup.Len())
		v0, ok := m16Dup.Get("k0")
		require.True(t, ok)
		assert.Equal(t, int64(999), v0.Int())

		// Exact dedupStackCap+1 (17) unique keys exercise the non-mutating hash-map path.
		unique17 := append(uniqueEntries, fmt.Sprintf(`{"key": "k%d", "value": {"intValue": "%d"}}`, dedupStackCap, dedupStackCap))
		m17Unique := unmarshalDupAttrs(t, "["+strings.Join(unique17, ",")+"]")
		require.Equal(t, dedupStackCap+1, m17Unique.Len())
		deduplicateMap(m17Unique)
		assertNoDuplicateKeysInMap(t, m17Unique)
		assert.Equal(t, dedupStackCap+1, m17Unique.Len())
	})

	t.Run("empty-string key and ValueTypeEmpty null duplicates", func(t *testing.T) {
		// Single empty-string key must not collide with zero-initialized stack slots.
		mSingleEmpty := unmarshalDupAttrs(t, `[
			{"key": "", "value": {"stringValue": "empty_key_val"}},
			{"key": "other", "value": {"stringValue": "ok"}}
		]`)
		deduplicateMap(mSingleEmpty)
		assertNoDuplicateKeysInMap(t, mSingleEmpty)
		assert.Equal(t, 2, mSingleEmpty.Len())
		ev, ok := mSingleEmpty.Get("")
		require.True(t, ok)
		assert.Equal(t, "empty_key_val", ev.Str())

		// Duplicated empty-string key keeps last.
		mDupEmpty := unmarshalDupAttrs(t, `[
			{"key": "", "value": {"stringValue": "first"}},
			{"key": "", "value": {"stringValue": "second"}}
		]`)
		deduplicateMap(mDupEmpty)
		assertNoDuplicateKeysInMap(t, mDupEmpty)
		assert.Equal(t, 1, mDupEmpty.Len())
		ev, ok = mDupEmpty.Get("")
		require.True(t, ok)
		assert.Equal(t, "second", ev.Str())

		// Null (ValueTypeEmpty) as first vs last duplicate.
		mNullFirst := unmarshalDupAttrs(t, `[
			{"key": "k", "value": {}},
			{"key": "k", "value": {"stringValue": "real"}}
		]`)
		deduplicateMap(mNullFirst)
		assert.Equal(t, 1, mNullFirst.Len())
		v, ok := mNullFirst.Get("k")
		require.True(t, ok)
		assert.Equal(t, pcommon.ValueTypeStr, v.Type())
		assert.Equal(t, "real", v.Str())

		mNullLast := unmarshalDupAttrs(t, `[
			{"key": "k", "value": {"stringValue": "real"}},
			{"key": "k", "value": {}}
		]`)
		deduplicateMap(mNullLast)
		assert.Equal(t, 1, mNullLast.Len())
		v, ok = mNullLast.Get("k")
		require.True(t, ok)
		assert.Equal(t, pcommon.ValueTypeEmpty, v.Type())
	})

	t.Run("deduplicateValue normalizes top-level slice body containing duplicate-key maps", func(t *testing.T) {
		raw := []byte(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"body":{"arrayValue":{"values":[
			{"kvlistValue":{"values":[
				{"key":"secret","value":{"stringValue":"first"}},
				{"key":"secret","value":{"stringValue":"second"}}
			]}}
		]}}}]}]}]}`)
		var u plog.JSONUnmarshaler
		ld, err := u.UnmarshalLogs(raw)
		require.NoError(t, err)
		body := ld.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Body()

		deduplicateValue(body)
		assertNoDuplicateKeysInValue(t, body)
		elem := body.Slice().At(0).Map()
		assert.Equal(t, 1, elem.Len())
		sec, ok := elem.Get("secret")
		require.True(t, ok)
		assert.Equal(t, "second", sec.Str())
	})
}

func BenchmarkDeduplicateMap_Unique10(b *testing.B) {
	m := pcommon.NewMap()
	for i := 0; i < 10; i++ {
		m.PutStr(fmt.Sprintf("attr.key.%d", i), "value")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		deduplicateMap(m)
	}
}

func BenchmarkDeduplicateMap_Unique16(b *testing.B) {
	m := pcommon.NewMap()
	for i := 0; i < 16; i++ {
		m.PutStr(fmt.Sprintf("attr.key.%d", i), "value")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		deduplicateMap(m)
	}
}

func BenchmarkDeduplicateMap_Unique32(b *testing.B) {
	m := pcommon.NewMap()
	for i := 0; i < 32; i++ {
		m.PutStr(fmt.Sprintf("attr.key.%d", i), "value")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		deduplicateMap(m)
	}
}

func BenchmarkDeduplicateMap_Unique64(b *testing.B) {
	m := pcommon.NewMap()
	for i := 0; i < 64; i++ {
		m.PutStr(fmt.Sprintf("attr.key.%d", i), "value")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		deduplicateMap(m)
	}
}
