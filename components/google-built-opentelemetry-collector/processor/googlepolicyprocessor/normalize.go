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
	"sync"

	"go.opentelemetry.io/collector/pdata/pcommon"
)

// dedupStackCap is the maximum map size checked for duplicate keys using a
// stack-allocated buffer (zero heap allocations on unique-key maps). Larger
// maps and maps that contain duplicates use a pooled Go hash map so worst-case
// time stays O(n).
const dedupStackCap = 16

// dedupPoolMaxLen caps the size of maps returned to dedupSeenPool so an
// unusually large payload does not pin oversized hash tables in memory.
const dedupPoolMaxLen = 256

type dedupSeenMap struct {
	m map[string]int
}

var dedupSeenPool = sync.Pool{
	New: func() any {
		return &dedupSeenMap{m: make(map[string]int, dedupStackCap*2)}
	},
}

// deduplicateMap removes duplicate keys from m in-place using last-write-wins
// semantics and recursively normalizes any nested map or slice values.
//
// OTLP defines attribute collections and KeyValueLists as maps with unique
// keys, while downstream exporters (such as Cloud Logging labels and Cloud
// Monitoring labels) apply last-write-wins. Normalizing incoming maps before
// policy evaluation ensures policies and downstream exporters see the same
// single value for each key, preventing trailing duplicate entries from
// bypassing filters, inverting ACTION_KEEP, spoofing resource labels, or
// leaking unredacted data.
//
// Maps whose keys are already unique (the standard case for compliant OTLP
// producers) are not mutated and allocate nothing on the stack path (up to
// dedupStackCap entries) or when reusing a pooled map (up to dedupPoolMaxLen).
func deduplicateMap(m pcommon.Map) {
	if m == (pcommon.Map{}) {
		return
	}
	n := m.Len()
	if n == 0 {
		return
	}
	if n == 1 {
		m.Range(func(_ string, v pcommon.Value) bool {
			deduplicateValue(v)
			return false
		})
		return
	}
	if !deduplicateMapTopLevel(m, n) {
		return
	}
	m.Range(func(_ string, v pcommon.Value) bool {
		deduplicateValue(v)
		return true
	})
}

// deduplicateValue recursively deduplicates any maps contained in v (directly
// or nested inside slices).
func deduplicateValue(v pcommon.Value) {
	if v == (pcommon.Value{}) {
		return
	}
	switch v.Type() {
	case pcommon.ValueTypeMap:
		deduplicateMap(v.Map())
	case pcommon.ValueTypeSlice:
		s := v.Slice()
		for i := 0; i < s.Len(); i++ {
			deduplicateValue(s.At(i))
		}
	}
}

// deduplicateMapTopLevel removes duplicate keys at the top level of m
// (last-write-wins) and reports whether m contained any composite (map or
// slice) values that require recursive traversal.
func deduplicateMapTopLevel(m pcommon.Map, n int) bool {
	if n <= dedupStackCap {
		var keys [dedupStackCap]string
		count := 0
		hasDup := false
		hasComposite := false
		m.Range(func(k string, v pcommon.Value) bool {
			if vt := v.Type(); vt == pcommon.ValueTypeMap || vt == pcommon.ValueTypeSlice {
				hasComposite = true
			}
			for j := 0; j < count; j++ {
				if keys[j] == k {
					hasDup = true
					return false
				}
			}
			keys[count] = k
			count++
			return true
		})
		if !hasDup {
			return hasComposite
		}
	}

	// Non-recursive: deduplicateMap only recurses into child values after
	// deduplicateMapTopLevel returns, so at most one pooled map is borrowed
	// per goroutine at any time.
	var pooled *dedupSeenMap
	var seen map[string]int
	if n <= dedupPoolMaxLen {
		pooled = dedupSeenPool.Get().(*dedupSeenMap)
		seen = pooled.m
	} else {
		seen = make(map[string]int, n)
	}

	hasDup := false
	hasComposite := false
	idx := 0
	m.Range(func(k string, v pcommon.Value) bool {
		if vt := v.Type(); vt == pcommon.ValueTypeMap || vt == pcommon.ValueTypeSlice {
			hasComposite = true
		}
		if _, exists := seen[k]; exists {
			hasDup = true
		}
		seen[k] = idx
		idx++
		return true
	})
	if hasDup {
		idx = 0
		m.RemoveIf(func(k string, _ pcommon.Value) bool {
			remove := idx != seen[k]
			idx++
			return remove
		})
	}
	if pooled != nil {
		clear(pooled.m)
		dedupSeenPool.Put(pooled)
	}
	return hasComposite
}
