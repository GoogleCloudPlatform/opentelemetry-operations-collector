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

// Package matcher provides the signal-agnostic matching engine shared by the
// log, metric, and trace filter policy packages.
//
// Policy evaluation is split in two: a per-signal target extractor pulls a
// value out of the telemetry item, and a signal-agnostic Predicate tests that
// value. Everything in this package belongs to the second half, so that the
// three filter packages agree on what "equality", "glob", "containment", and
// the numeric comparisons mean.
//
// All compilation happens once at policy load time, so the hot path never
// parses a path segment or type-switches on a protobuf oneof. Extracted values
// are carried as plain Go values in an `any` rather than as pcommon.Value:
// boxing still costs an allocation for most types, but it avoids pdata's
// heavier per-call AnyValue allocation.
package matcher

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"unicode/utf8"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
	"go.opentelemetry.io/collector/pdata/pcommon"
)

// ErrMissingPredicate is returned when a matcher omits its predicate or sets it
// to a nil value.
var ErrMissingPredicate = errors.New("matcher must specify a valid predicate")

// ErrMissingValue is returned when a mutation operation omits its Value or sets
// it to a nil variant.
var ErrMissingValue = errors.New("operation must specify a valid value")

// ErrNonFiniteDouble is returned when a Value or NumericValue specifies a
// non-finite double_value (NaN or ±Inf).
var ErrNonFiniteDouble = errors.New("double_value must be finite")

// Predicate tests an extracted target value. The exists flag reports whether
// the extractor found the target at all, which lets predicates distinguish a
// missing field from a zero-valued one.
type Predicate func(val any, exists bool) bool

// CompilePredicate compiles a shared Predicate protobuf message into a
// Predicate closure. The negate flag inverts the compiled result.
func CompilePredicate(predicate *policyv1.Predicate, negate bool) (Predicate, error) {
	if predicate == nil {
		return nil, ErrMissingPredicate
	}

	var (
		pred Predicate
		err  error
	)
	switch p := predicate.GetKind().(type) {
	case *policyv1.Predicate_Existence:
		pred = func(_ any, exists bool) bool { return exists }

	case *policyv1.Predicate_Equality:
		if p.Equality.GetKind() == nil {
			return nil, ErrMissingPredicate
		}
		if dv, ok := p.Equality.GetKind().(*policyv1.Value_DoubleValue); ok && !isFinite(dv.DoubleValue) {
			return nil, ErrNonFiniteDouble
		}
		expected := p.Equality
		pred = func(val any, exists bool) bool {
			return present(val, exists) && valueEquals(val, expected)
		}

	case *policyv1.Predicate_Glob:
		pattern := p.Glob
		pred = func(val any, exists bool) bool {
			return present(val, exists) && valueMatchesGlob(val, pattern)
		}

	case *policyv1.Predicate_ExclusiveMinimum:
		pred, err = numericPredicate(p.ExclusiveMinimum, func(c int) bool { return c > 0 })

	case *policyv1.Predicate_InclusiveMinimum:
		pred, err = numericPredicate(p.InclusiveMinimum, func(c int) bool { return c >= 0 })

	case *policyv1.Predicate_ExclusiveMaximum:
		pred, err = numericPredicate(p.ExclusiveMaximum, func(c int) bool { return c < 0 })

	case *policyv1.Predicate_InclusiveMaximum:
		pred, err = numericPredicate(p.InclusiveMaximum, func(c int) bool { return c <= 0 })

	case *policyv1.Predicate_Containment:
		if p.Containment.GetKind() == nil {
			return nil, ErrMissingPredicate
		}
		if dv, ok := p.Containment.GetKind().(*policyv1.Value_DoubleValue); ok && !isFinite(dv.DoubleValue) {
			return nil, ErrNonFiniteDouble
		}
		expected := p.Containment
		pred = func(val any, exists bool) bool {
			return present(val, exists) && valueContains(val, expected)
		}

	default:
		return nil, fmt.Errorf("%w: got %T", ErrMissingPredicate, predicate.GetKind())
	}
	if err != nil {
		return nil, err
	}

	if negate {
		inner := pred
		return func(val any, exists bool) bool { return !inner(val, exists) }, nil
	}
	return pred, nil
}

func numericPredicate(expected *policyv1.NumericValue, accept func(cmp int) bool) (Predicate, error) {
	if expected.GetKind() == nil {
		return nil, ErrMissingPredicate
	}
	if dv, ok := expected.GetKind().(*policyv1.NumericValue_DoubleValue); ok && !isFinite(dv.DoubleValue) {
		return nil, ErrNonFiniteDouble
	}
	return func(val any, exists bool) bool {
		if !present(val, exists) {
			return false
		}
		cmp, ok := compareNumeric(val, expected)
		return ok && accept(cmp)
	}, nil
}

func isFinite(d float64) bool {
	return !math.IsNaN(d) && !math.IsInf(d, 0)
}

// present reports whether the extractor produced something worth testing.
// Extractors report exists=false for absent and empty-string fields but may
// still return a non-nil value, which the value-comparing predicates accept.
func present(val any, exists bool) bool {
	return exists || val != nil
}

// PathStep is one segment of an AttributePath.
type PathStep struct {
	Key string
}

// CompilePath pre-parses an AttributePath into PathSteps. The kind label names
// the attribute source (for example "log" or "datapoint") in error messages.
func CompilePath(attrPath *policyv1.AttributePath, kind string) ([]PathStep, error) {
	if attrPath == nil || len(attrPath.GetSegments()) == 0 {
		return nil, fmt.Errorf("%s attribute path cannot be empty", kind)
	}
	segments := attrPath.GetSegments()
	steps := make([]PathStep, len(segments))
	for i, seg := range segments {
		if seg == "" {
			return nil, fmt.Errorf("%s attribute path segment[%d] cannot be empty", kind, i)
		}
		steps[i] = PathStep{Key: seg}
	}
	return steps, nil
}

// getLast returns the last entry in m matching key (last-write-wins), matching
// how Go maps, protobuf maps, OTel SDK attribute sets, and Cloud Logging /
// Cloud Monitoring exporters resolve duplicate keys.
func getLast(m pcommon.Map, key string) (pcommon.Value, bool) {
	var (
		foundVal pcommon.Value
		found    bool
	)
	m.Range(func(k string, v pcommon.Value) bool {
		if k == key {
			foundVal = v
			found = true
		}
		return true
	})
	return foundVal, found
}

// getLastCount returns the last entry in m matching key and the number of
// entries with that key.
func getLastCount(m pcommon.Map, key string) (pcommon.Value, int) {
	var (
		foundVal pcommon.Value
		count    int
	)
	m.Range(func(k string, v pcommon.Value) bool {
		if k == key {
			foundVal = v
			count++
		}
		return true
	})
	return foundVal, count
}

// deduplicateKeyKeepFirst removes any occurrences of key after the first.
// Used immediately after Put* or PutEmpty+CopyTo, which update the first entry.
func deduplicateKeyKeepFirst(m pcommon.Map, key string) {
	seen := false
	hasDup := false
	m.Range(func(k string, _ pcommon.Value) bool {
		if k == key {
			if seen {
				hasDup = true
				return false
			}
			seen = true
		}
		return true
	})
	if !hasDup {
		return
	}
	kept := false
	m.RemoveIf(func(k string, _ pcommon.Value) bool {
		if k != key {
			return false
		}
		if !kept {
			kept = true
			return false
		}
		return true
	})
}

// deduplicateKeyKeepLast removes any earlier duplicate occurrences of key in m,
// retaining only the last occurrence.
func deduplicateKeyKeepLast(m pcommon.Map, key string) {
	lastIdx := -1
	count := 0
	idx := 0
	m.Range(func(k string, _ pcommon.Value) bool {
		if k == key {
			lastIdx = idx
			count++
		}
		idx++
		return true
	})
	if count <= 1 {
		return
	}
	idx = 0
	m.RemoveIf(func(k string, _ pcommon.Value) bool {
		remove := k == key && idx != lastIdx
		idx++
		return remove
	})
}

// deduplicatePrefixKeepLast removes shadowed earlier duplicate ancestor entries
// along prefix so only the last-write-wins path survives.
func deduplicatePrefixKeepLast(attrs pcommon.Map, prefix []PathStep) {
	curr := attrs
	for _, step := range prefix {
		deduplicateKeyKeepLast(curr, step.Key)
		child, ok := curr.Get(step.Key)
		if !ok || child.Type() != pcommon.ValueTypeMap {
			return
		}
		curr = child.Map()
	}
}

// EvalPath walks the compiled path through an attribute map, descending into
// nested maps using last-write-wins resolution for duplicate keys, and returns
// the leaf value converted to a plain Go value.
func EvalPath(attrs pcommon.Map, steps []PathStep) (any, bool) {
	val, ok := EvalPathValue(attrs, steps)
	if !ok {
		return nil, false
	}
	return ValueToAny(val), true
}

// EvalPathValue walks the compiled path through an attribute map, descending into
// nested maps using last-write-wins resolution for duplicate keys, and returns
// the raw pcommon.Value without boxing to any.
func EvalPathValue(attrs pcommon.Map, steps []PathStep) (pcommon.Value, bool) {
	if len(steps) == 0 || attrs == (pcommon.Map{}) {
		return pcommon.Value{}, false
	}
	val, ok := getLast(attrs, steps[0].Key)
	if !ok {
		return pcommon.Value{}, false
	}
	for _, step := range steps[1:] {
		if val.Type() != pcommon.ValueTypeMap {
			return pcommon.Value{}, false
		}
		child, found := getLast(val.Map(), step.Key)
		if !found {
			return pcommon.Value{}, false
		}
		val = child
	}
	return val, true
}

// VisitPathValues invokes fn on every pcommon.Value reachable along steps in
// attrs (including duplicate keys at leaf or ancestor levels) and returns true
// if fn returned true for at least one value.
func VisitPathValues(attrs pcommon.Map, steps []PathStep, fn func(pcommon.Value) bool) bool {
	if len(steps) == 0 || attrs == (pcommon.Map{}) {
		return false
	}
	key := steps[0].Key
	var modified bool
	if len(steps) == 1 {
		attrs.Range(func(k string, v pcommon.Value) bool {
			if k == key && fn(v) {
				modified = true
			}
			return true
		})
		return modified
	}
	rest := steps[1:]
	attrs.Range(func(k string, v pcommon.Value) bool {
		if k == key && v.Type() == pcommon.ValueTypeMap {
			if VisitPathValues(v.Map(), rest, fn) {
				modified = true
			}
		}
		return true
	})
	return modified
}

// PathExists reports whether the path exists in attrs (either as an existing leaf
// or as an existing intermediate non-map that obstructs path creation), using
// last-write-wins resolution for duplicate keys.
func PathExists(attrs pcommon.Map, steps []PathStep) bool {
	if len(steps) == 0 || attrs == (pcommon.Map{}) {
		return false
	}
	val, ok := getLast(attrs, steps[0].Key)
	if !ok {
		return false
	}
	for _, step := range steps[1:] {
		if val.Type() != pcommon.ValueTypeMap {
			return true
		}
		child, found := getLast(val.Map(), step.Key)
		if !found {
			return false
		}
		val = child
	}
	return true
}

// CompilePathSetter pre-compiles an AttributePath and Value into a closure that
// inserts or overwrites the target attribute in a pcommon.Map.
//
// Intermediate maps are created automatically when missing. When an existing
// intermediate segment is not a map, the closure leaves the map unmodified and
// returns false regardless of upsert. When upsert is false and the leaf key
// already exists, the closure leaves the map unmodified and returns false.
// When mutating a path with duplicate keys, trailing duplicates of the written
// leaf key and shadowed earlier duplicate ancestor maps are pruned.
func CompilePathSetter(attrPath *policyv1.AttributePath, kind string, val *policyv1.Value, upsert bool) (func(pcommon.Map) bool, error) {
	steps, err := CompilePath(attrPath, kind)
	if err != nil {
		return nil, err
	}
	putLeaf, err := compileMapValuePutter(val)
	if err != nil {
		return nil, err
	}

	leafKey := steps[len(steps)-1].Key
	if len(steps) == 1 {
		return func(attrs pcommon.Map) bool {
			if attrs == (pcommon.Map{}) {
				return false
			}
			if !upsert {
				if _, exists := attrs.Get(leafKey); exists {
					return false
				}
			}
			putLeaf(attrs, leafKey)
			if upsert {
				deduplicateKeyKeepFirst(attrs, leafKey)
			}
			return true
		}, nil
	}

	prefix := steps[:len(steps)-1]
	return func(attrs pcommon.Map) bool {
		if attrs == (pcommon.Map{}) {
			return false
		}
		parent, hadDup, ok := resolveParentMap(attrs, prefix)
		if !ok {
			return false
		}
		if !upsert {
			if _, exists := parent.Get(leafKey); exists {
				return false
			}
		}
		putLeaf(parent, leafKey)
		if upsert {
			deduplicateKeyKeepFirst(parent, leafKey)
		}
		if hadDup {
			deduplicatePrefixKeepLast(attrs, prefix)
		}
		return true
	}, nil
}

// CompilePathValueSetter pre-compiles an AttributePath into a closure that
// inserts or overwrites the target attribute with a given pcommon.Value.
// Intermediate maps are created automatically when missing. When an existing
// intermediate segment is not a map, the closure leaves the map unmodified and
// returns false regardless of upsert. When upsert is false and the target
// already exists (as a leaf or intermediate non-map), the returned closure
// leaves the map unmodified and returns false.
// When mutating a path with duplicate keys, trailing duplicates of the written
// leaf key and shadowed earlier duplicate ancestor maps are pruned after
// copying srcVal.
func CompilePathValueSetter(attrPath *policyv1.AttributePath, kind string, upsert bool) (func(pcommon.Map, pcommon.Value) bool, error) {
	steps, err := CompilePath(attrPath, kind)
	if err != nil {
		return nil, err
	}

	leafKey := steps[len(steps)-1].Key
	if len(steps) == 1 {
		return func(attrs pcommon.Map, srcVal pcommon.Value) bool {
			if attrs == (pcommon.Map{}) {
				return false
			}
			if !upsert {
				if _, exists := attrs.Get(leafKey); exists {
					return false
				}
			}
			dest := attrs.PutEmpty(leafKey)
			srcVal.CopyTo(dest)
			if upsert {
				deduplicateKeyKeepFirst(attrs, leafKey)
			}
			return true
		}, nil
	}

	prefix := steps[:len(steps)-1]
	return func(attrs pcommon.Map, srcVal pcommon.Value) bool {
		if attrs == (pcommon.Map{}) {
			return false
		}
		if !upsert && PathExists(attrs, steps) {
			return false
		}
		parent, hadDup, ok := resolveParentMap(attrs, prefix)
		if !ok {
			return false
		}
		if !upsert {
			if _, exists := parent.Get(leafKey); exists {
				return false
			}
		}
		dest := parent.PutEmpty(leafKey)
		srcVal.CopyTo(dest)
		if upsert {
			deduplicateKeyKeepFirst(parent, leafKey)
		}
		if hadDup {
			deduplicatePrefixKeepLast(attrs, prefix)
		}
		return true
	}, nil
}

// resolveParentMap walks prefix segments in attrs using last-write-wins
// resolution for duplicate keys, creating missing intermediate maps on the fly.
// If any existing intermediate segment is not a map, it returns
// (pcommon.Map{}, false, false) without modifying attrs. Because an existing
// key (intermediate or leaf) can only be reached if every ancestor map in
// prefix already existed, single-pass map creation never leaves behind partial
// intermediate maps when returning false. hadDup reports whether any existing
// prefix segment had duplicate keys.
func resolveParentMap(attrs pcommon.Map, prefix []PathStep) (pcommon.Map, bool, bool) {
	curr := attrs
	hadDup := false
	for _, step := range prefix {
		child, count := getLastCount(curr, step.Key)
		if count == 0 {
			curr = curr.PutEmptyMap(step.Key)
			continue
		}
		if count > 1 {
			hadDup = true
		}
		if child.Type() != pcommon.ValueTypeMap {
			return pcommon.Map{}, false, false
		}
		curr = child.Map()
	}
	return curr, hadDup, true
}

func compileMapValuePutter(val *policyv1.Value) (func(pcommon.Map, string), error) {
	if val == nil {
		return nil, ErrMissingValue
	}
	switch v := val.GetKind().(type) {
	case *policyv1.Value_StringValue:
		s := v.StringValue
		return func(m pcommon.Map, key string) { m.PutStr(key, s) }, nil
	case *policyv1.Value_IntValue:
		n := v.IntValue
		return func(m pcommon.Map, key string) { m.PutInt(key, n) }, nil
	case *policyv1.Value_DoubleValue:
		d := v.DoubleValue
		if !isFinite(d) {
			return nil, ErrNonFiniteDouble
		}
		return func(m pcommon.Map, key string) { m.PutDouble(key, d) }, nil
	case *policyv1.Value_BoolValue:
		b := v.BoolValue
		return func(m pcommon.Map, key string) { m.PutBool(key, b) }, nil
	case *policyv1.Value_BytesValue:
		raw := bytes.Clone(v.BytesValue)
		return func(m pcommon.Map, key string) { m.PutEmptyBytes(key).FromRaw(raw) }, nil
	default:
		return nil, ErrMissingValue
	}
}

// CompileValueSetter validates a Value proto and returns a closure that writes
// the typed scalar into a destination pcommon.Value with zero hot-path type
// switching.
func CompileValueSetter(val *policyv1.Value) (func(pcommon.Value), error) {
	if val == nil {
		return nil, ErrMissingValue
	}
	switch v := val.GetKind().(type) {
	case *policyv1.Value_StringValue:
		s := v.StringValue
		return func(dest pcommon.Value) { dest.SetStr(s) }, nil
	case *policyv1.Value_IntValue:
		n := v.IntValue
		return func(dest pcommon.Value) { dest.SetInt(n) }, nil
	case *policyv1.Value_DoubleValue:
		d := v.DoubleValue
		if !isFinite(d) {
			return nil, ErrNonFiniteDouble
		}
		return func(dest pcommon.Value) { dest.SetDouble(d) }, nil
	case *policyv1.Value_BoolValue:
		b := v.BoolValue
		return func(dest pcommon.Value) { dest.SetBool(b) }, nil
	case *policyv1.Value_BytesValue:
		raw := bytes.Clone(v.BytesValue)
		return func(dest pcommon.Value) { dest.SetEmptyBytes().FromRaw(raw) }, nil
	default:
		return nil, ErrMissingValue
	}
}

// CompilePathRemover pre-compiles an AttributePath into a closure that deletes
// the target key from a pcommon.Map without creating intermediate maps.
// It removes all occurrences of the target key (handling duplicate keys at both
// the leaf and any intermediate ancestor maps) and returns true iff at least
// one occurrence of the target key existed and was removed.
func CompilePathRemover(attrPath *policyv1.AttributePath, kind string) (func(pcommon.Map) bool, error) {
	steps, err := CompilePath(attrPath, kind)
	if err != nil {
		return nil, err
	}
	leafKey := steps[len(steps)-1].Key
	isLeaf := func(k string, _ pcommon.Value) bool { return k == leafKey }
	if len(steps) == 1 {
		return func(attrs pcommon.Map) bool {
			if attrs == (pcommon.Map{}) {
				return false
			}
			if _, exists := attrs.Get(leafKey); !exists {
				return false
			}
			attrs.RemoveIf(isLeaf)
			return true
		}, nil
	}
	prefix := steps[:len(steps)-1]
	return func(attrs pcommon.Map) bool {
		return removePath(attrs, prefix, leafKey, isLeaf)
	}, nil
}

// removePath recursively removes all occurrences of leafKey under every map
// matching prefix, returning true if at least one leaf entry was removed.
func removePath(curr pcommon.Map, prefix []PathStep, leafKey string, isLeaf func(string, pcommon.Value) bool) bool {
	if curr == (pcommon.Map{}) {
		return false
	}
	if len(prefix) == 0 {
		if _, exists := curr.Get(leafKey); !exists {
			return false
		}
		curr.RemoveIf(isLeaf)
		return true
	}
	key := prefix[0].Key
	rest := prefix[1:]
	var removed bool
	curr.Range(func(k string, v pcommon.Value) bool {
		if k == key && v.Type() == pcommon.ValueTypeMap {
			if removePath(v.Map(), rest, leafKey, isLeaf) {
				removed = true
			}
		}
		return true
	})
	return removed
}

// ValueToAny converts a pcommon.Value into the representation that predicates
// operate on. Scalars and slices become plain Go values to avoid pdata
// allocations; maps are returned as pcommon.Map (never serialized to a string)
// so existence evaluates to true while scalar, string, and slice predicates
// evaluate to false without extra allocations.
func ValueToAny(v pcommon.Value) any {
	switch v.Type() {
	case pcommon.ValueTypeEmpty:
		return nil
	case pcommon.ValueTypeStr:
		return v.Str()
	case pcommon.ValueTypeInt:
		return v.Int()
	case pcommon.ValueTypeDouble:
		return v.Double()
	case pcommon.ValueTypeBool:
		return v.Bool()
	case pcommon.ValueTypeBytes:
		return v.Bytes().AsRaw()
	case pcommon.ValueTypeSlice:
		s := v.Slice()
		res := make([]any, s.Len())
		for i := 0; i < s.Len(); i++ {
			res[i] = ValueToAny(s.At(i))
		}
		return res
	case pcommon.ValueTypeMap:
		return v.Map()
	default:
		return nil
	}
}

// Equals reports whether the extracted value equals the policy's expected
// Value, comparing within the type selected by the expected value's oneof.
func valueEquals(val any, expected *policyv1.Value) bool {
	switch exp := expected.GetKind().(type) {
	case *policyv1.Value_StringValue:
		s, ok := asString(val)
		return ok && s == exp.StringValue
	case *policyv1.Value_IntValue:
		cmp, ok := compareWithInt64(val, exp.IntValue)
		return ok && cmp == 0
	case *policyv1.Value_DoubleValue:
		cmp, ok := compareWithFloat64(val, exp.DoubleValue)
		return ok && cmp == 0
	case *policyv1.Value_BoolValue:
		b, ok := val.(bool)
		return ok && b == exp.BoolValue
	case *policyv1.Value_BytesValue:
		b, ok := asBytes(val)
		return ok && bytes.Equal(b, exp.BytesValue)
	default:
		return false
	}
}

// Glob reports whether the extracted value matches the shell-style glob
// pattern (`*` matches zero or more characters, `?` matches any single
// character). The match is anchored to the full string, is case-sensitive, and
// applies strictly to string-like values.
func valueMatchesGlob(val any, pattern string) bool {
	s, ok := asString(val)
	if !ok {
		return false
	}
	return globMatch(pattern, s)
}

func globMatch(pattern, s string) bool {
	pi, ti := 0, 0
	starIdx := -1
	matchIdx := 0

	for ti < len(s) {
		if pi < len(pattern) && pattern[pi] == '*' {
			starIdx = pi
			matchIdx = ti
			pi++
			continue
		}
		if pi < len(pattern) {
			pr, pw := utf8.DecodeRuneInString(pattern[pi:])
			_, tw := utf8.DecodeRuneInString(s[ti:])
			if pr == '?' || pattern[pi:pi+pw] == s[ti:ti+tw] {
				pi += pw
				ti += tw
				continue
			}
		}
		if starIdx != -1 {
			pi = starIdx + 1
			_, tw := utf8.DecodeRuneInString(s[matchIdx:])
			matchIdx += tw
			ti = matchIdx
			continue
		}
		return false
	}

	for pi < len(pattern) && pattern[pi] == '*' {
		pi++
	}

	return pi == len(pattern)
}

// Contains reports containment: membership for slice values, substring for
// strings, and subslice for bytes.
func valueContains(val any, expected *policyv1.Value) bool {
	if elems, ok := val.([]any); ok {
		for _, elem := range elems {
			if valueEquals(elem, expected) {
				return true
			}
		}
		return false
	}

	switch exp := expected.GetKind().(type) {
	case *policyv1.Value_StringValue:
		s, ok := asString(val)
		return ok && strings.Contains(s, exp.StringValue)
	case *policyv1.Value_BytesValue:
		b, ok := asBytes(val)
		return ok && bytes.Contains(b, exp.BytesValue)
	default:
		return false
	}
}

// CompareNumeric compares the extracted value against the policy's expected
// NumericValue, returning -1, 0, or 1. The second result is false when the
// extracted value is not numeric or the expected value is unset.
func compareNumeric(val any, expected *policyv1.NumericValue) (int, bool) {
	switch exp := expected.GetKind().(type) {
	case *policyv1.NumericValue_IntValue:
		return compareWithInt64(val, exp.IntValue)
	case *policyv1.NumericValue_DoubleValue:
		return compareWithFloat64(val, exp.DoubleValue)
	default:
		return 0, false
	}
}

func compare[T int64 | uint64 | float64](a, b T) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

// asString renders the string-like extracted values. TraceID and SpanID are
// carried as their native pdata types to avoid hot-path allocations, so they
// are rendered to their lowercase hex form only when a string is needed.
func asString(val any) (string, bool) {
	switch v := val.(type) {
	case string:
		return v, true
	case pcommon.TraceID:
		return v.String(), true
	case pcommon.SpanID:
		return v.String(), true
	default:
		return "", false
	}
}

// asBytes exposes byte-slice extracted values. Identifier fields (TraceID and
// SpanID) match canonical lowercase hex strings only, never raw bytes_value.
func asBytes(val any) ([]byte, bool) {
	b, ok := val.([]byte)
	return b, ok
}

// compareWithInt64 compares a numeric val against an int64 expected value by
// exact mathematical value without lossy int64->float64 casts.
func compareWithInt64(val any, expected int64) (int, bool) {
	switch v := val.(type) {
	case int64:
		return compare(v, expected), true
	case int:
		return compare(int64(v), expected), true
	case int32:
		return compare(int64(v), expected), true
	case uint32:
		return compare(int64(v), expected), true
	case uint64:
		if v <= math.MaxInt64 {
			return compare(int64(v), expected), true
		}
		return 1, true
	case float64:
		cmp, ok := compareInt64Float64(expected, v)
		return -cmp, ok
	case float32:
		cmp, ok := compareInt64Float64(expected, float64(v))
		return -cmp, ok
	default:
		return 0, false
	}
}

// compareWithFloat64 compares a numeric val against a float64 expected value by
// exact mathematical value without lossy int64->float64 casts.
func compareWithFloat64(val any, expected float64) (int, bool) {
	if math.IsNaN(expected) {
		return 0, false
	}
	switch v := val.(type) {
	case float64:
		if math.IsNaN(v) {
			return 0, false
		}
		return compare(v, expected), true
	case float32:
		f := float64(v)
		if math.IsNaN(f) {
			return 0, false
		}
		return compare(f, expected), true
	case int64:
		return compareInt64Float64(v, expected)
	case int:
		return compareInt64Float64(int64(v), expected)
	case int32:
		return compareInt64Float64(int64(v), expected)
	case uint32:
		return compareInt64Float64(int64(v), expected)
	case uint64:
		if v <= math.MaxInt64 {
			return compareInt64Float64(int64(v), expected)
		}
		return compareUint64Float64(v, expected)
	default:
		return 0, false
	}
}

// compareInt64Float64 compares an int64 and float64 by exact mathematical value.
// Returns (0, false) when f is NaN.
func compareInt64Float64(i int64, f float64) (int, bool) {
	if math.IsNaN(f) {
		return 0, false
	}
	// -2^63 is exactly representable as float64 (-0x1p63), as is 2^63 (0x1p63).
	// Every int64 lies in [-2^63, 2^63 - 1], and every float64 in [-2^63, 2^63)
	// has a truncated integer part in [-2^63, 2^63 - 1024] that converts to
	// int64 without overflow or loss of precision.
	if f < -0x1p63 {
		return 1, true
	}
	if f >= 0x1p63 {
		return -1, true
	}
	trunc := math.Trunc(f)
	fi := int64(trunc)
	if i < fi {
		return -1, true
	}
	if i > fi {
		return 1, true
	}
	if f > trunc {
		return -1, true
	}
	if f < trunc {
		return 1, true
	}
	return 0, true
}

// compareUint64Float64 compares a uint64 and float64 by exact mathematical value.
// Returns (0, false) when f is NaN.
func compareUint64Float64(u uint64, f float64) (int, bool) {
	if math.IsNaN(f) {
		return 0, false
	}
	if f < 0 {
		return 1, true
	}
	// 2^64 (0x1p64) is exactly representable as float64; every float64 in
	// [0, 2^64) has a truncated integer part in [0, 2^64 - 2048] that converts
	// to uint64 without overflow or loss of precision.
	if f >= 0x1p64 {
		return -1, true
	}
	trunc := math.Trunc(f)
	fu := uint64(trunc)
	if u < fu {
		return -1, true
	}
	if u > fu {
		return 1, true
	}
	if f > trunc {
		return -1, true
	}
	return 0, true
}

// CompileStringRedactor compiles an optional RE2 regex pattern and replacement
// string into a closure that returns (redacted, true) when a target string is
// modified, or ("", false) when the string is unchanged. When regexPattern is
// empty, the entire input string is replaced with replacement.
func CompileStringRedactor(regexPattern, replacement string) (func(string) (string, bool), error) {
	if regexPattern == "" {
		return func(s string) (string, bool) {
			if s == replacement {
				return "", false
			}
			return replacement, true
		}, nil
	}
	re, err := regexp.Compile(regexPattern)
	if err != nil {
		return nil, fmt.Errorf("invalid redact regex %q: %w", regexPattern, err)
	}
	return func(s string) (string, bool) {
		redacted := re.ReplaceAllString(s, replacement)
		if redacted == s {
			return "", false
		}
		return redacted, true
	}, nil
}
