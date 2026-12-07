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

package tracefilter

import (
	"testing"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/internal/matcher"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
)

var (
	// testTraceIDBytes renders as "0102030405060708090a0b0c0d0e0f10".
	testTraceIDBytes = [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	// testSpanIDBytes renders as "0102030405060708".
	testSpanIDBytes = [8]byte{1, 2, 3, 4, 5, 6, 7, 8}
	// testParentSpanIDBytes renders as "0a0b0c0d0e0f1011".
	testParentSpanIDBytes = [8]byte{10, 11, 12, 13, 14, 15, 16, 17}
)

const (
	testTraceIDHex      = "0102030405060708090a0b0c0d0e0f10"
	testSpanIDHex       = "0102030405060708"
	testParentSpanIDHex = "0a0b0c0d0e0f1011"
)

func newTestSpanBundle() (ptrace.Span, ptrace.ScopeSpans, ptrace.ResourceSpans) {
	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	rs.Resource().Attributes().PutStr("cloud.zone", "us-central1-a")

	ss := rs.ScopeSpans().AppendEmpty()
	ss.Scope().SetName("my.library")
	ss.Scope().SetVersion("v1.2.3")
	ss.SetSchemaUrl("https://opentelemetry.io/schemas/1.24.0")
	ss.Scope().Attributes().PutStr("scope.tag", "backend")

	span := ss.Spans().AppendEmpty()
	span.SetName("healthcheck.ping")
	span.SetKind(ptrace.SpanKindServer)
	span.SetTraceID(pcommon.TraceID(testTraceIDBytes))
	span.SetSpanID(pcommon.SpanID(testSpanIDBytes))
	span.SetParentSpanID(pcommon.SpanID(testParentSpanIDBytes))
	span.Status().SetCode(ptrace.StatusCodeError)
	span.Status().SetMessage("upstream unavailable")
	span.Attributes().PutStr("http.method", "GET")
	span.Attributes().PutInt("http.status_code", 200)
	span.Attributes().PutDouble("latency_seconds", 1.25)
	span.Attributes().PutBool("feature.enabled", true)
	span.Attributes().PutEmptyBytes("binary.id").FromRaw([]byte{0x01, 0x02, 0x03})

	roles := span.Attributes().PutEmptySlice("user.roles")
	roles.AppendEmpty().SetStr("viewer")
	roles.AppendEmpty().SetStr("admin")

	meta := span.Attributes().PutEmptyMap("metadata")
	meta.PutStr("env", "prod")

	items := span.Attributes().PutEmptySlice("items")
	item0 := items.AppendEmpty().SetEmptyMap()
	item0.PutStr("id", "item-001")

	return span, ss, rs
}

func traceContext(span ptrace.Span, scope ptrace.ScopeSpans, res ptrace.ResourceSpans) googlepolicy.TraceContext {
	return googlepolicy.TraceContext{
		Span:              span,
		Resource:          res.Resource(),
		Scope:             scope.Scope(),
		ResourceSchemaURL: res.SchemaUrl(),
		ScopeSchemaURL:    scope.SchemaUrl(),
	}
}

func evalTrace(pol *Policy, span ptrace.Span, scope ptrace.ScopeSpans, res ptrace.ResourceSpans) googlepolicy.FilterResult {
	return pol.FilterTrace(traceContext(span, scope, res))
}

func matchesTrace(pol *Policy, span ptrace.Span, scope ptrace.ScopeSpans, res ptrace.ResourceSpans) bool {
	return pol.matchesContext(traceContext(span, scope, res))
}

// dropPolicy builds a single-matcher drop policy around target/predicate.
func dropPolicy(id string, target *policyv1.TraceFieldSelector, predicate *policyv1.Predicate, negate bool) *policyv1.TraceFilterPolicy {
	return &policyv1.TraceFilterPolicy{
		Id: id,
		Matchers: []*policyv1.TraceMatcher{
			{
				Target:    target,
				Predicate: predicate,
				Negated:   negate,
			},
		},
	}
}

func recordFieldTarget(f policyv1.SpanRecordField) *policyv1.TraceFieldSelector {
	return &policyv1.TraceFieldSelector{
		Target: &policyv1.TraceFieldSelector_RecordField{RecordField: f},
	}
}

func scopeFieldTarget(f policyv1.ScopeField) *policyv1.TraceFieldSelector {
	return &policyv1.TraceFieldSelector{
		Target: &policyv1.TraceFieldSelector_ScopeField{ScopeField: f},
	}
}

func spanAttrTarget(path ...string) *policyv1.TraceFieldSelector {
	return &policyv1.TraceFieldSelector{
		Target: &policyv1.TraceFieldSelector_SpanAttributePath{
			SpanAttributePath: &policyv1.AttributePath{Segments: path},
		},
	}
}

func equalsString(s string) *policyv1.Predicate {
	return &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
		Equality: &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: s}},
	}}
}

func TestPolicyValidationErrors(t *testing.T) {
	tests := []struct {
		name      string
		proto     *policyv1.TraceFilterPolicy
		errExpect error
	}{
		{
			name:      "nil proto",
			proto:     nil,
			errExpect: ErrNilProto,
		},
		{
			name: "missing id",
			proto: &policyv1.TraceFilterPolicy{
				Id: "",
				Matchers: []*policyv1.TraceMatcher{
					{
						Target:    recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME),
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
					},
				},
			},
			errExpect: ErrMissingID,
		},
		{
			name: "missing matchers",
			proto: &policyv1.TraceFilterPolicy{
				Id:       "p2",
				Matchers: []*policyv1.TraceMatcher{},
			},
			errExpect: ErrMissingMatchers,
		},
		{
			name: "matcher missing target",
			proto: &policyv1.TraceFilterPolicy{
				Id: "p3",
				Matchers: []*policyv1.TraceMatcher{
					{
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
					},
				},
			},
			errExpect: ErrMissingTarget,
		},
		{
			name: "matcher empty target oneof",
			proto: &policyv1.TraceFilterPolicy{
				Id: "p3-empty-oneof",
				Matchers: []*policyv1.TraceMatcher{
					{
						Target:    &policyv1.TraceFieldSelector{},
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
					},
				},
			},
			errExpect: ErrMissingTarget,
		},
		{
			name: "matcher unspecified span record field",
			proto: &policyv1.TraceFilterPolicy{
				Id: "p3-unspecified-record",
				Matchers: []*policyv1.TraceMatcher{
					{
						Target:    recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_UNSPECIFIED),
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
					},
				},
			},
			errExpect: assert.AnError,
		},
		{
			name: "matcher unspecified scope field",
			proto: &policyv1.TraceFilterPolicy{
				Id: "p3-unspecified-scope",
				Matchers: []*policyv1.TraceMatcher{
					{
						Target:    scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_UNSPECIFIED),
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
					},
				},
			},
			errExpect: assert.AnError,
		},
		{
			name: "matcher missing predicate",
			proto: &policyv1.TraceFilterPolicy{
				Id: "p4",
				Matchers: []*policyv1.TraceMatcher{
					{
						Target: recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME),
					},
				},
			},
			errExpect: ErrMissingPredicate,
		},
		{
			name: "matcher empty span attribute path",
			proto: &policyv1.TraceFilterPolicy{
				Id: "p6-span-attr",
				Matchers: []*policyv1.TraceMatcher{
					{
						Target: &policyv1.TraceFieldSelector{
							Target: &policyv1.TraceFieldSelector_SpanAttributePath{
								SpanAttributePath: &policyv1.AttributePath{},
							},
						},
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
					},
				},
			},
			errExpect: assert.AnError,
		},
		{
			name: "matcher empty resource attribute path",
			proto: &policyv1.TraceFilterPolicy{
				Id: "p6-res-attr",
				Matchers: []*policyv1.TraceMatcher{
					{
						Target: &policyv1.TraceFieldSelector{
							Target: &policyv1.TraceFieldSelector_ResourceAttributePath{
								ResourceAttributePath: &policyv1.AttributePath{},
							},
						},
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
					},
				},
			},
			errExpect: assert.AnError,
		},
		{
			name: "matcher empty scope attribute path",
			proto: &policyv1.TraceFilterPolicy{
				Id: "p6-scope-attr",
				Matchers: []*policyv1.TraceMatcher{
					{
						Target: &policyv1.TraceFieldSelector{
							Target: &policyv1.TraceFieldSelector_ScopeAttributePath{
								ScopeAttributePath: &policyv1.AttributePath{},
							},
						},
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
					},
				},
			},
			errExpect: assert.AnError,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewPolicyFromProto(tt.proto)
			require.Error(t, err)
			if tt.errExpect != assert.AnError {
				assert.ErrorIs(t, err, tt.errExpect)
			}
		})
	}
}

func TestPolicyMatchingAndDrop(t *testing.T) {
	span, scope, res := newTestSpanBundle()

	t.Run("Drop matching span", func(t *testing.T) {
		pb := dropPolicy(
			"drop-healthcheck",
			recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME),
			&policyv1.Predicate{Kind: &policyv1.Predicate_Glob{Glob: "healthcheck*"}},
			false,
		)

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.Equal(t, "drop-healthcheck", pol.PolicyName())
		assert.Equal(t, PolicyType, pol.PolicyType())
		assert.Equal(t, googlepolicy.PolicyClassTransformation, pol.PolicyClass())
		assert.Equal(t, []googlepolicy.Signal{googlepolicy.SignalTraces}, pol.TargetSignals())
		assert.NotNil(t, pol.Proto())
		assert.NoError(t, pol.Validate())

		assert.True(t, matchesTrace(pol, span, scope, res))
		assert.Equal(t, googlepolicy.FilterDrop, evalTrace(pol, span, scope, res))
	})

	t.Run("Drop non-matching span", func(t *testing.T) {
		pb := dropPolicy(
			"drop-non-matching",
			recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME),
			equalsString("not the span name"),
			false,
		)

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)

		assert.False(t, matchesTrace(pol, span, scope, res))
		assert.Equal(t, googlepolicy.FilterNoMatch, evalTrace(pol, span, scope, res))
	})

	t.Run("Multiple matchers AND semantics", func(t *testing.T) {
		pb := &policyv1.TraceFilterPolicy{
			Id: "and-matchers",
			Matchers: []*policyv1.TraceMatcher{
				{
					Target:    recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME),
					Predicate: equalsString("healthcheck.ping"),
				},
				{
					Target:    recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_KIND),
					Predicate: equalsString("SERVER"),
				},
			},
		}

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.True(t, matchesTrace(pol, span, scope, res))

		// If one matcher does not match, the entire policy should not match.
		pb.Matchers[1].Predicate = equalsString("CLIENT")
		pol2, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.False(t, matchesTrace(pol2, span, scope, res))
		assert.Equal(t, googlepolicy.FilterNoMatch, evalTrace(pol2, span, scope, res))
	})

	t.Run("Negate matcher", func(t *testing.T) {
		pb := dropPolicy(
			"negate-test",
			spanAttrTarget("http.method"),
			equalsString("POST"), // does not match GET
			true,                 // negated -> true
		)

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.True(t, matchesTrace(pol, span, scope, res))
		assert.Equal(t, googlepolicy.FilterDrop, evalTrace(pol, span, scope, res))

		// Un-negated, the same matcher does not match.
		pb.Matchers[0].Negated = false
		pol2, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.False(t, matchesTrace(pol2, span, scope, res))
	})

	t.Run("Span, resource and scope attribute selectors", func(t *testing.T) {
		pb := &policyv1.TraceFilterPolicy{
			Id: "attr-selectors",
			Matchers: []*policyv1.TraceMatcher{
				{
					Target:    spanAttrTarget("http.method"),
					Predicate: equalsString("GET"),
				},
				{
					Target: &policyv1.TraceFieldSelector{
						Target: &policyv1.TraceFieldSelector_ResourceAttributePath{
							ResourceAttributePath: &policyv1.AttributePath{Segments: []string{"cloud.zone"}},
						},
					},
					Predicate: equalsString("us-central1-a"),
				},
				{
					Target: &policyv1.TraceFieldSelector{
						Target: &policyv1.TraceFieldSelector_ScopeAttributePath{
							ScopeAttributePath: &policyv1.AttributePath{Segments: []string{"scope.tag"}},
						},
					},
					Predicate: equalsString("backend"),
				},
			},
		}

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.True(t, matchesTrace(pol, span, scope, res))
	})

	t.Run("Scope field selectors", func(t *testing.T) {
		pb := &policyv1.TraceFilterPolicy{
			Id: "scope-fields",
			Matchers: []*policyv1.TraceMatcher{
				{
					Target:    scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_NAME),
					Predicate: equalsString("my.library"),
				},
				{
					Target:    scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_VERSION),
					Predicate: equalsString("v1.2.3"),
				},
				{
					Target:    scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_SCHEMA_URL),
					Predicate: equalsString("https://opentelemetry.io/schemas/1.24.0"),
				},
			},
		}

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.True(t, matchesTrace(pol, span, scope, res))
	})

	t.Run("Record field selectors", func(t *testing.T) {
		pb := &policyv1.TraceFilterPolicy{
			Id: "record-fields",
			Matchers: []*policyv1.TraceMatcher{
				{
					Target:    recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME),
					Predicate: equalsString("healthcheck.ping"),
				},
				{
					Target:    recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_KIND),
					Predicate: equalsString("SERVER"),
				},
				{
					Target:    recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_TRACE_ID),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
				},
				{
					Target:    recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_SPAN_ID),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
				},
				{
					Target:    recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_PARENT_SPAN_ID),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
				},
			},
		}

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.True(t, matchesTrace(pol, span, scope, res))
	})

	t.Run("Typed span attribute matchers", func(t *testing.T) {
		pb := &policyv1.TraceFilterPolicy{
			Id: "typed-test",
			Matchers: []*policyv1.TraceMatcher{
				{
					Target: spanAttrTarget("feature.enabled"),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: &policyv1.Value{Kind: &policyv1.Value_BoolValue{BoolValue: true}},
					}},
				},
				{
					Target: spanAttrTarget("latency_seconds"),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: &policyv1.Value{Kind: &policyv1.Value_DoubleValue{DoubleValue: 1.25}},
					}},
				},
				{
					Target: spanAttrTarget("http.status_code"),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: &policyv1.Value{Kind: &policyv1.Value_IntValue{IntValue: 200}},
					}},
				},
				{
					Target: spanAttrTarget("binary.id"),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: &policyv1.Value{Kind: &policyv1.Value_BytesValue{BytesValue: []byte{0x01, 0x02, 0x03}}},
					}},
				},
			},
		}

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.True(t, matchesTrace(pol, span, scope, res))
	})

	t.Run("Numeric comparisons (gt, gte, lt, lte)", func(t *testing.T) {
		pb := &policyv1.TraceFilterPolicy{
			Id: "numeric-test",
			Matchers: []*policyv1.TraceMatcher{
				{
					Target: spanAttrTarget("http.status_code"),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_InclusiveMinimum{
						InclusiveMinimum: &policyv1.NumericValue{Kind: &policyv1.NumericValue_IntValue{IntValue: 200}},
					}},
				},
				{
					Target: spanAttrTarget("http.status_code"),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_ExclusiveMaximum{
						ExclusiveMaximum: &policyv1.NumericValue{Kind: &policyv1.NumericValue_IntValue{IntValue: 300}},
					}},
				},
				{
					Target: spanAttrTarget("latency_seconds"),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_ExclusiveMinimum{
						ExclusiveMinimum: &policyv1.NumericValue{Kind: &policyv1.NumericValue_DoubleValue{DoubleValue: 1.0}},
					}},
				},
				{
					Target: spanAttrTarget("latency_seconds"),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_InclusiveMaximum{
						InclusiveMaximum: &policyv1.NumericValue{Kind: &policyv1.NumericValue_DoubleValue{DoubleValue: 1.25}},
					}},
				},
			},
		}

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.True(t, matchesTrace(pol, span, scope, res))
	})

	t.Run("Contains predicate (list membership, string substring, bytes)", func(t *testing.T) {
		pb := &policyv1.TraceFilterPolicy{
			Id: "contains-test",
			Matchers: []*policyv1.TraceMatcher{
				// Array membership: user.roles contains "admin".
				{
					Target: spanAttrTarget("user.roles"),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Containment{
						Containment: &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: "admin"}},
					}},
				},
				// Substring: span name contains "check.p".
				{
					Target: recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Containment{
						Containment: &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: "check.p"}},
					}},
				},
				// Bytes subsequence: binary.id contains [0x02, 0x03].
				{
					Target: spanAttrTarget("binary.id"),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Containment{
						Containment: &policyv1.Value{Kind: &policyv1.Value_BytesValue{BytesValue: []byte{0x02, 0x03}}},
					}},
				},
			},
		}

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.True(t, matchesTrace(pol, span, scope, res))

		// Non-matching list item.
		pb.Matchers[0].Predicate = &policyv1.Predicate{Kind: &policyv1.Predicate_Containment{
			Containment: &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: "superadmin"}},
		}}
		pol2, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.False(t, matchesTrace(pol2, span, scope, res))
	})
}

// TestIDFieldsMatchHexOnly pins the representation of the native
// pcommon.TraceID / pcommon.SpanID values returned by the ID extractors: string
// predicates see the lowercase hex spelling, while bytes_value predicates
// evaluate to false.
func TestIDFieldsMatchHexOnly(t *testing.T) {
	span, scope, res := newTestSpanBundle()

	tests := []struct {
		name      string
		field     policyv1.SpanRecordField
		predicate *policyv1.Predicate
		want      bool
	}{
		{
			name:      "trace id equals hex string",
			field:     policyv1.SpanRecordField_SPAN_RECORD_FIELD_TRACE_ID,
			predicate: equalsString(testTraceIDHex),
			want:      true,
		},
		{
			name:      "trace id glob on hex string",
			field:     policyv1.SpanRecordField_SPAN_RECORD_FIELD_TRACE_ID,
			predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Glob{Glob: "0102*0f10"}},
			want:      true,
		},
		{
			name:  "trace id contains hex substring",
			field: policyv1.SpanRecordField_SPAN_RECORD_FIELD_TRACE_ID,
			predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Containment{
				Containment: &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: "090a0b0c"}},
			}},
			want: true,
		},
		{
			name:  "trace id equals raw bytes does not match",
			field: policyv1.SpanRecordField_SPAN_RECORD_FIELD_TRACE_ID,
			predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
				Equality: &policyv1.Value{Kind: &policyv1.Value_BytesValue{BytesValue: testTraceIDBytes[:]}},
			}},
			want: false,
		},
		{
			name:  "trace id contains raw byte subsequence does not match",
			field: policyv1.SpanRecordField_SPAN_RECORD_FIELD_TRACE_ID,
			predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Containment{
				Containment: &policyv1.Value{Kind: &policyv1.Value_BytesValue{BytesValue: []byte{0x03, 0x04, 0x05}}},
			}},
			want: false,
		},
		{
			name:      "span id equals hex string",
			field:     policyv1.SpanRecordField_SPAN_RECORD_FIELD_SPAN_ID,
			predicate: equalsString(testSpanIDHex),
			want:      true,
		},
		{
			name:      "span id glob on hex string",
			field:     policyv1.SpanRecordField_SPAN_RECORD_FIELD_SPAN_ID,
			predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Glob{Glob: "0102030405060708"}},
			want:      true,
		},
		{
			name:  "span id equals raw bytes does not match",
			field: policyv1.SpanRecordField_SPAN_RECORD_FIELD_SPAN_ID,
			predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
				Equality: &policyv1.Value{Kind: &policyv1.Value_BytesValue{BytesValue: testSpanIDBytes[:]}},
			}},
			want: false,
		},
		{
			name:  "span id contains raw byte subsequence does not match",
			field: policyv1.SpanRecordField_SPAN_RECORD_FIELD_SPAN_ID,
			predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Containment{
				Containment: &policyv1.Value{Kind: &policyv1.Value_BytesValue{BytesValue: []byte{0x06, 0x07, 0x08}}},
			}},
			want: false,
		},
		{
			name:      "parent span id equals hex string",
			field:     policyv1.SpanRecordField_SPAN_RECORD_FIELD_PARENT_SPAN_ID,
			predicate: equalsString(testParentSpanIDHex),
			want:      true,
		},
		{
			name:      "parent span id glob on hex string",
			field:     policyv1.SpanRecordField_SPAN_RECORD_FIELD_PARENT_SPAN_ID,
			predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Glob{Glob: "0a0b*"}},
			want:      true,
		},
		{
			name:  "parent span id equals raw bytes does not match",
			field: policyv1.SpanRecordField_SPAN_RECORD_FIELD_PARENT_SPAN_ID,
			predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
				Equality: &policyv1.Value{Kind: &policyv1.Value_BytesValue{BytesValue: testParentSpanIDBytes[:]}},
			}},
			want: false,
		},
		{
			name:  "parent span id contains raw byte subsequence does not match",
			field: policyv1.SpanRecordField_SPAN_RECORD_FIELD_PARENT_SPAN_ID,
			predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Containment{
				Containment: &policyv1.Value{Kind: &policyv1.Value_BytesValue{BytesValue: []byte{0x0f, 0x10, 0x11}}},
			}},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pol, err := NewPolicyFromProto(dropPolicy("id-"+tt.name, recordFieldTarget(tt.field), tt.predicate, false))
			require.NoError(t, err)
			assert.Equal(t, tt.want, matchesTrace(pol, span, scope, res))
		})
	}

	t.Run("wrong hex string does not match", func(t *testing.T) {
		pol, err := NewPolicyFromProto(dropPolicy(
			"wrong-hex",
			recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_TRACE_ID),
			equalsString("ffffffffffffffffffffffffffffffff"),
			false,
		))
		require.NoError(t, err)
		assert.False(t, matchesTrace(pol, span, scope, res))
	})

	t.Run("wrong raw bytes do not match", func(t *testing.T) {
		pol, err := NewPolicyFromProto(dropPolicy(
			"wrong-bytes",
			recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_SPAN_ID),
			&policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
				Equality: &policyv1.Value{Kind: &policyv1.Value_BytesValue{BytesValue: []byte{0xff, 0xff}}},
			}},
			false,
		))
		require.NoError(t, err)
		assert.False(t, matchesTrace(pol, span, scope, res))
	})
}

// TestZeroIDsReportAbsent covers root spans and spans emitted without IDs: the
// extractors report exists=false, so `exists` is false and `exists` + negate is
// true (the documented way to target root spans).
func TestZeroIDsReportAbsent(t *testing.T) {
	bareSpan := ptrace.NewSpan()
	bareSpan.SetName("root")
	bareScope := ptrace.NewScopeSpans()
	bareRes := ptrace.NewResourceSpans()

	fields := []policyv1.SpanRecordField{
		policyv1.SpanRecordField_SPAN_RECORD_FIELD_TRACE_ID,
		policyv1.SpanRecordField_SPAN_RECORD_FIELD_SPAN_ID,
		policyv1.SpanRecordField_SPAN_RECORD_FIELD_PARENT_SPAN_ID,
	}

	for _, field := range fields {
		t.Run(field.String()+" absent", func(t *testing.T) {
			pol, err := NewPolicyFromProto(dropPolicy(
				"exists-"+field.String(),
				recordFieldTarget(field),
				&policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
				false,
			))
			require.NoError(t, err)
			assert.False(t, matchesTrace(pol, bareSpan, bareScope, bareRes))
			assert.Equal(t, googlepolicy.FilterNoMatch, evalTrace(pol, bareSpan, bareScope, bareRes))
		})

		t.Run(field.String()+" absent negated", func(t *testing.T) {
			pol, err := NewPolicyFromProto(dropPolicy(
				"not-exists-"+field.String(),
				recordFieldTarget(field),
				&policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
				true,
			))
			require.NoError(t, err)
			assert.True(t, matchesTrace(pol, bareSpan, bareScope, bareRes))
			assert.Equal(t, googlepolicy.FilterDrop, evalTrace(pol, bareSpan, bareScope, bareRes))
		})
	}

	t.Run("child span parent id exists", func(t *testing.T) {
		child := ptrace.NewSpan()
		child.SetParentSpanID(pcommon.SpanID(testParentSpanIDBytes))

		pol, err := NewPolicyFromProto(dropPolicy(
			"child-has-parent",
			recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_PARENT_SPAN_ID),
			&policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
			false,
		))
		require.NoError(t, err)
		assert.True(t, matchesTrace(pol, child, bareScope, bareRes))
	})
}

// TestRootSpanParentSpanIDEmptyString pins the dual contract that
// SPAN_RECORD_FIELD_PARENT_SPAN_ID carries for root spans, per
// proto/policy/v1/trace_filter_policy.proto:
//
//   - "When evaluated with `existence`, this evaluates to false for root spans
//     (and true with `negated: true`, allowing explicit targeting or exemption
//     of root spans)."
//   - "When evaluated against string predicates (`equality`, `glob`,
//     `containment`), a root span matches against the empty string `\"\"`."
//
// Satisfying both at once is why the extractor returns a present-but-empty
// ("", false) for a root span (matching TRACE_ID and SPAN_ID): matcher.present()
// keys off val != nil, so string predicates still run while `existence` stays
// false.
//
// This restores the coverage that was lost when
// googlepolicyprocessor.TestEvaluator_TraceAllTargetsAndRootSpanParentID was
// deleted; a regression here silently breaks every "drop root spans" policy.
func TestRootSpanParentSpanIDEmptyString(t *testing.T) {
	rootSpan := ptrace.NewSpan()
	rootSpan.SetName("root")
	scope := ptrace.NewScopeSpans()
	res := ptrace.NewResourceSpans()

	childSpan := ptrace.NewSpan()
	childSpan.SetName("child")
	childSpan.SetParentSpanID(pcommon.SpanID(testParentSpanIDBytes))

	parentIDTarget := recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_PARENT_SPAN_ID)

	t.Run("root span equals empty string matches", func(t *testing.T) {
		pol, err := NewPolicyFromProto(dropPolicy("drop-root-equals", parentIDTarget, equalsString(""), false))
		require.NoError(t, err)
		assert.True(t, matchesTrace(pol, rootSpan, scope, res))
		assert.Equal(t, googlepolicy.FilterDrop, evalTrace(pol, rootSpan, scope, res))
	})

	t.Run("root span glob empty matches", func(t *testing.T) {
		pol, err := NewPolicyFromProto(dropPolicy(
			"drop-root-glob",
			parentIDTarget,
			&policyv1.Predicate{Kind: &policyv1.Predicate_Glob{Glob: ""}},
			false,
		))
		require.NoError(t, err)
		assert.True(t, matchesTrace(pol, rootSpan, scope, res))
		assert.Equal(t, googlepolicy.FilterDrop, evalTrace(pol, rootSpan, scope, res))
	})

	t.Run("root span exists still reports absent", func(t *testing.T) {
		pol, err := NewPolicyFromProto(dropPolicy(
			"root-exists",
			parentIDTarget,
			&policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
			false,
		))
		require.NoError(t, err)
		assert.False(t, matchesTrace(pol, rootSpan, scope, res))
		assert.Equal(t, googlepolicy.FilterNoMatch, evalTrace(pol, rootSpan, scope, res))

		// ... which is what makes `exists` + negate the root-span selector.
		negated, err := NewPolicyFromProto(dropPolicy(
			"root-not-exists",
			parentIDTarget,
			&policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
			true,
		))
		require.NoError(t, err)
		assert.True(t, matchesTrace(negated, rootSpan, scope, res))
	})

	t.Run("child span does not match empty string", func(t *testing.T) {
		pol, err := NewPolicyFromProto(dropPolicy("drop-root-equals", parentIDTarget, equalsString(""), false))
		require.NoError(t, err)
		assert.False(t, matchesTrace(pol, childSpan, scope, res))
		assert.Equal(t, googlepolicy.FilterNoMatch, evalTrace(pol, childSpan, scope, res))

		globPol, err := NewPolicyFromProto(dropPolicy(
			"drop-root-glob",
			parentIDTarget,
			&policyv1.Predicate{Kind: &policyv1.Predicate_Glob{Glob: ""}},
			false,
		))
		require.NoError(t, err)
		assert.False(t, matchesTrace(globPol, childSpan, scope, res))
	})
}

// TestZeroTraceAndSpanIDMatchEmptyString verifies that empty/all-zero
// SPAN_RECORD_FIELD_TRACE_ID and SPAN_RECORD_FIELD_SPAN_ID match empty string
// predicates consistently with SPAN_RECORD_FIELD_PARENT_SPAN_ID while still
// reporting existence=false.
func TestZeroTraceAndSpanIDMatchEmptyString(t *testing.T) {
	bareSpan := ptrace.NewSpan()
	bareSpan.SetName("no-ids")
	scope := ptrace.NewScopeSpans()
	res := ptrace.NewResourceSpans()

	fields := []policyv1.SpanRecordField{
		policyv1.SpanRecordField_SPAN_RECORD_FIELD_TRACE_ID,
		policyv1.SpanRecordField_SPAN_RECORD_FIELD_SPAN_ID,
	}

	for _, field := range fields {
		t.Run(field.String()+" equals empty string", func(t *testing.T) {
			pol, err := NewPolicyFromProto(dropPolicy("zero-"+field.String(), recordFieldTarget(field), equalsString(""), false))
			require.NoError(t, err)
			assert.True(t, matchesTrace(pol, bareSpan, scope, res))
			assert.Equal(t, googlepolicy.FilterDrop, evalTrace(pol, bareSpan, scope, res))
		})

		t.Run(field.String()+" glob empty", func(t *testing.T) {
			pol, err := NewPolicyFromProto(dropPolicy(
				"zero-glob-"+field.String(),
				recordFieldTarget(field),
				&policyv1.Predicate{Kind: &policyv1.Predicate_Glob{Glob: ""}},
				false,
			))
			require.NoError(t, err)
			assert.True(t, matchesTrace(pol, bareSpan, scope, res))
		})

		t.Run(field.String()+" contains empty string", func(t *testing.T) {
			pol, err := NewPolicyFromProto(dropPolicy(
				"zero-contains-"+field.String(),
				recordFieldTarget(field),
				&policyv1.Predicate{Kind: &policyv1.Predicate_Containment{
					Containment: &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: ""}},
				}},
				false,
			))
			require.NoError(t, err)
			assert.True(t, matchesTrace(pol, bareSpan, scope, res))
		})

		t.Run(field.String()+" non-empty string does not match", func(t *testing.T) {
			pol, err := NewPolicyFromProto(dropPolicy("zero-non-empty-"+field.String(), recordFieldTarget(field), equalsString("0000000000000000"), false))
			require.NoError(t, err)
			assert.False(t, matchesTrace(pol, bareSpan, scope, res))
		})
	}
}

// TestEmptyContextFields covers a zero-valued TraceContext, where every
// extractor must report the target as absent rather than panicking.
func TestEmptyContextFields(t *testing.T) {
	targets := []*policyv1.TraceFieldSelector{
		recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME),
		recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_TRACE_ID),
		recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_SPAN_ID),
		recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_PARENT_SPAN_ID),
		recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_KIND),
		spanAttrTarget("http.method"),
		{
			Target: &policyv1.TraceFieldSelector_ResourceAttributePath{
				ResourceAttributePath: &policyv1.AttributePath{Segments: []string{"cloud.zone"}},
			},
		},
		{
			Target: &policyv1.TraceFieldSelector_ScopeAttributePath{
				ScopeAttributePath: &policyv1.AttributePath{Segments: []string{"scope.tag"}},
			},
		},
		scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_NAME),
		scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_VERSION),
		scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_SCHEMA_URL),
	}

	for i, target := range targets {
		pol, err := NewPolicyFromProto(dropPolicy("empty-ctx", target, &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}}, false))
		require.NoError(t, err, "target index %d", i)
		assert.Equal(t, googlepolicy.FilterNoMatch, pol.FilterTrace(googlepolicy.TraceContext{}), "target index %d", i)
	}
}

func TestSpanKindString(t *testing.T) {
	tests := []struct {
		kind ptrace.SpanKind
		want string
	}{
		{ptrace.SpanKindUnspecified, "INTERNAL"},
		{ptrace.SpanKindInternal, "INTERNAL"},
		{ptrace.SpanKindServer, "SERVER"},
		{ptrace.SpanKindClient, "CLIENT"},
		{ptrace.SpanKindProducer, "PRODUCER"},
		{ptrace.SpanKindConsumer, "CONSUMER"},
	}
	for _, tt := range tests {
		t.Run(tt.want+"/"+tt.kind.String(), func(t *testing.T) {
			assert.Equal(t, tt.want, SpanKindString(tt.kind))
		})
	}
}

// TestKindDefaults checks the OTLP default surfaced through the matcher: an
// unset span kind reads as INTERNAL.
func TestKindDefaults(t *testing.T) {
	bare := ptrace.NewSpan()
	bareScope := ptrace.NewScopeSpans()
	bareRes := ptrace.NewResourceSpans()

	kindPol, err := NewPolicyFromProto(dropPolicy(
		"default-kind",
		recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_KIND),
		equalsString("INTERNAL"),
		false,
	))
	require.NoError(t, err)
	assert.True(t, matchesTrace(kindPol, bare, bareScope, bareRes))

	existsKind, err := NewPolicyFromProto(dropPolicy(
		"exists-kind",
		recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_KIND),
		&policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
		false,
	))
	require.NoError(t, err)
	assert.True(t, matchesTrace(existsKind, bare, bareScope, bareRes))

	// An empty name reports as absent.
	existsName, err := NewPolicyFromProto(dropPolicy(
		"exists-name",
		recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME),
		&policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
		false,
	))
	require.NoError(t, err)
	assert.False(t, matchesTrace(existsName, bare, bareScope, bareRes))
}

// TestEmptyScopeFieldsReportAbsent covers a scope with no name, version, or
// schema URL set.
func TestEmptyScopeFieldsReportAbsent(t *testing.T) {
	span := ptrace.NewSpan()
	scope := ptrace.NewScopeSpans()
	res := ptrace.NewResourceSpans()

	fields := []policyv1.ScopeField{
		policyv1.ScopeField_SCOPE_FIELD_NAME,
		policyv1.ScopeField_SCOPE_FIELD_VERSION,
		policyv1.ScopeField_SCOPE_FIELD_SCHEMA_URL,
	}
	for _, field := range fields {
		t.Run(field.String(), func(t *testing.T) {
			pol, err := NewPolicyFromProto(dropPolicy(
				"scope-"+field.String(),
				scopeFieldTarget(field),
				&policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
				false,
			))
			require.NoError(t, err)
			assert.False(t, matchesTrace(pol, span, scope, res))
		})
	}
}

func TestNestedAttributePaths(t *testing.T) {
	span, scope, res := newTestSpanBundle()

	tests := []struct {
		name string
		path []string
		want bool
	}{
		{name: "map descent", path: []string{"metadata", "env"}, want: true},
		{name: "slice traversal into nested map is unsupported", path: []string{"items", "0", "id"}, want: false},
		{name: "slice traversal into scalar element is unsupported", path: []string{"user.roles", "1"}, want: false},
		{name: "slice traversal with non-numeric segment is unsupported", path: []string{"items", "id"}, want: false},
		{name: "missing top-level key", path: []string{"nope"}, want: false},
		{name: "missing nested key", path: []string{"metadata", "nope"}, want: false},
		{name: "descend into scalar", path: []string{"http.method", "sub"}, want: false},
		{name: "descend into bytes", path: []string{"binary.id", "0"}, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pol, err := NewPolicyFromProto(dropPolicy(
				"path-"+tt.name,
				spanAttrTarget(tt.path...),
				&policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
				false,
			))
			require.NoError(t, err)
			assert.Equal(t, tt.want, matchesTrace(pol, span, scope, res))
		})
	}

	t.Run("nested leaf values", func(t *testing.T) {
		pb := &policyv1.TraceFilterPolicy{
			Id: "nested-values",
			Matchers: []*policyv1.TraceMatcher{
				{
					Target:    spanAttrTarget("metadata", "env"),
					Predicate: equalsString("prod"),
				},
			},
		}
		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.True(t, matchesTrace(pol, span, scope, res))
	})
}

func TestDriverLoadPolicy(t *testing.T) {
	raw := map[string]any{
		"type": "trace_filter",
		"id":   "loaded-via-driver",
		"matchers": []any{
			map[string]any{
				"target": map[string]any{
					"record_field": "SPAN_RECORD_FIELD_NAME",
				},
				"predicate": map[string]any{
					"equality": map[string]any{
						"string_value": "drop this span",
					},
				},
			},
		},
	}

	p, err := googlepolicy.LoadPolicy("trace_filter", raw)
	require.NoError(t, err)
	assert.Equal(t, "loaded-via-driver", p.PolicyName())
	assert.Equal(t, PolicyType, p.PolicyType())
	assert.Equal(t, googlepolicy.PolicyClassTransformation, p.PolicyClass())

	tpe, ok := p.(googlepolicy.TraceFilterPolicyEvaluator)
	require.True(t, ok)

	span, scope, res := newTestSpanBundle()
	span.SetName("drop this span")
	ctx := traceContext(span, scope, res)
	assert.Equal(t, googlepolicy.FilterDrop, tpe.FilterTrace(ctx))

	span.SetName("keep this span")
	assert.Equal(t, googlepolicy.FilterNoMatch, tpe.FilterTrace(ctx))
}

// TestDriverLoadsFromProto covers the path a policy delivered over xDS takes:
// the registered driver is handed the decoded message and compiles it, with no
// serialization in between. The proto reaching the constructor unchanged is the
// property that matters -- it is what makes the round trip removable.
func TestDriverLoadsFromProto(t *testing.T) {
	pb := dropPolicy("from-proto", recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME), equalsString("drop me"), false)

	p, err := driver.LoadPolicyProto(pb)
	require.NoError(t, err)
	assert.Equal(t, "from-proto", p.PolicyName())

	pol, ok := p.(*Policy)
	require.True(t, ok)
	assert.Same(t, pb, pol.Proto())
}

// TestDriverRejectsForeignProto pins the guard that keeps a misrouted policy
// from being silently coerced: the driver only accepts its own message.
func TestDriverRejectsForeignProto(t *testing.T) {
	_, err := driver.LoadPolicyProto(&policyv1.LogFilterPolicy{Id: "wrong-signal"})

	require.ErrorIs(t, err, googlepolicy.ErrPolicyProtoMismatch)
}

func TestUnsetSpanKindReportsPresent(t *testing.T) {
	bare := ptrace.NewSpan() // SpanKindUnspecified
	bareScope := ptrace.NewScopeSpans()
	bareRes := ptrace.NewResourceSpans()

	// Unset SpanKind is treated as "INTERNAL" and reports exists=true.
	notExistsKindPol, err := NewPolicyFromProto(dropPolicy(
		"not-exists-kind",
		recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_KIND),
		&policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
		true,
	))
	require.NoError(t, err)
	assert.False(t, matchesTrace(notExistsKindPol, bare, bareScope, bareRes))
}

func TestDriverLoadPolicyErrors(t *testing.T) {
	tests := []struct {
		name    string
		raw     map[string]any
		wantErr error
	}{
		{
			name: "empty id",
			raw: map[string]any{
				"type": "trace_filter",
				"id":   "",
				"matchers": []any{
					map[string]any{
						"target":    map[string]any{"record_field": "SPAN_RECORD_FIELD_NAME"},
						"predicate": map[string]any{"equality": map[string]any{"string_value": "x"}},
					},
				},
			},
			wantErr: googlepolicy.ErrPolicyFailedValidation,
		},
		{
			name: "missing target due to typo'd nested field",
			raw: map[string]any{
				"type": "trace_filter",
				"id":   "typo-nested",
				"matchers": []any{
					map[string]any{
						"target": map[string]any{
							"recordfield": "SPAN_RECORD_FIELD_NAME", // unknown field rejected by DiscardUnknown: false -> load error
						},
						"predicate": map[string]any{"equality": map[string]any{"string_value": "x"}},
					},
				},
			},
			wantErr: googlepolicy.ErrPolicyFailedToLoad,
		},
		{
			name: "unrecognized numeric enum value",
			raw: map[string]any{
				"type": "trace_filter",
				"id":   "bad-enum-num",
				"matchers": []any{
					map[string]any{
						"target": map[string]any{
							"record_field": 999,
						},
						"predicate": map[string]any{"equality": map[string]any{"string_value": "x"}},
					},
				},
			},
			wantErr: googlepolicy.ErrPolicyFailedValidation,
		},
		{
			name: "valid proto but no matchers",
			raw: map[string]any{
				"type": "trace_filter",
				"id":   "no-matchers",
			},
			wantErr: googlepolicy.ErrPolicyFailedValidation,
		},
		{
			name: "unmarshalable config value",
			raw: map[string]any{
				"type":     "trace_filter",
				"id":       "bad-json",
				"matchers": make(chan int),
			},
			wantErr: googlepolicy.ErrPolicyFailedToLoad,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := googlepolicy.LoadPolicy(PolicyType, tt.raw)
			require.Error(t, err)
			assert.ErrorIs(t, err, tt.wantErr)
		})
	}
}

// TestDriverLoadPolicyRejectsUnknownFields pins atomic fail-open behavior
// (DiscardUnknown: false and wire GetUnknown checks): when a policy contains
// unrecognized top-level or nested fields, the entire policy is rejected rather
// than partially applied.
func TestDriverLoadPolicyRejectsUnknownFields(t *testing.T) {
	t.Run("top-level unknown JSON field", func(t *testing.T) {
		raw := map[string]any{
			"type":             "trace_filter",
			"id":               "unknown-top-field-trace-policy",
			"future_top_field": "unexpected_server_metadata",
			"matchers": []any{
				map[string]any{
					"target":    map[string]any{"record_field": "SPAN_RECORD_FIELD_NAME"},
					"predicate": map[string]any{"existence": map[string]any{}},
				},
			},
		}
		_, err := googlepolicy.LoadPolicy(PolicyType, raw)
		require.Error(t, err)
		assert.ErrorIs(t, err, googlepolicy.ErrPolicyFailedToLoad)
	})

	t.Run("nested matcher unknown JSON field", func(t *testing.T) {
		raw := map[string]any{
			"type": "trace_filter",
			"id":   "unknown-nested-field-trace-policy",
			"matchers": []any{
				map[string]any{
					"target":              map[string]any{"record_field": "SPAN_RECORD_FIELD_NAME"},
					"predicate":           map[string]any{"existence": map[string]any{}},
					"future_matcher_hint": true,
				},
			},
		}
		_, err := googlepolicy.LoadPolicy(PolicyType, raw)
		require.Error(t, err)
		assert.ErrorIs(t, err, googlepolicy.ErrPolicyFailedToLoad)
	})

	t.Run("unknown wire fields on proto rejected", func(t *testing.T) {
		pb := dropPolicy(
			"unknown-wire-trace-policy",
			recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME),
			&policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
			false,
		)
		pb.Matchers[0].ProtoReflect().SetUnknown([]byte{0x88, 0x06, 0x01}) // field 99, varint 1

		_, err := driver.LoadPolicyProto(pb)
		require.Error(t, err)
		assert.ErrorIs(t, err, googlepolicy.ErrPolicyFailedValidation)
		assert.ErrorIs(t, err, googlepolicy.ErrPolicyUnknownFields)
	})
}

func TestUnsetSpanStringFieldsReportAbsent(t *testing.T) {
	span := ptrace.NewSpan()
	scope := ptrace.NewScopeSpans()
	res := ptrace.NewResourceSpans()
	ctx := traceContext(span, scope, res)

	targets := []*policyv1.TraceFieldSelector{
		recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME),
		scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_NAME),
		scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_VERSION),
		scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_SCHEMA_URL),
	}

	for _, target := range targets {
		extract, err := matcher.CompileTraceExtractor(target)
		require.NoError(t, err)
		val, exists := extract(ctx)
		assert.False(t, exists, "target %v must report exists=false when unset", target)
		assert.Nil(t, val, "target %v must report nil value when unset", target)

		// Glob must not match unset string fields.
		globPol, err := NewPolicyFromProto(dropPolicy("glob", target, &policyv1.Predicate{Kind: &policyv1.Predicate_Glob{Glob: "*"}}, false))
		require.NoError(t, err)
		assert.Equal(t, googlepolicy.FilterNoMatch, globPol.FilterTrace(ctx))

		// Equals empty string must not match unset string fields.
		equalsEmptyPol, err := NewPolicyFromProto(dropPolicy("equals-empty", target, equalsString(""), false))
		require.NoError(t, err)
		assert.Equal(t, googlepolicy.FilterNoMatch, equalsEmptyPol.FilterTrace(ctx))
	}

	// By contrast, root span ParentSpanID intentionally returns ("", false) per spec so equals: "" matches.
	parentExtract, err := matcher.CompileTraceExtractor(recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_PARENT_SPAN_ID))
	require.NoError(t, err)
	val, exists := parentExtract(ctx)
	assert.False(t, exists)
	assert.Equal(t, "", val)
}

// TestDriverRoutesItsProto pins the link between the proto a control plane puts
// on the wire and the policy type this driver is registered under. It is the
// only reason a TraceFilterPolicy delivered over xDS reaches this package:
// the wire message carries no policy type of its own, so the registry has to
// recognise it by descriptor.
func TestDriverRoutesItsProto(t *testing.T) {
	protoName := (&policyv1.TraceFilterPolicy{}).ProtoReflect().Descriptor().FullName()

	got, ok := googlepolicy.PolicyTypeForProto(protoName)
	require.True(t, ok, "no policy type is registered for %s, so trace filter policies cannot be routed", protoName)
	assert.Equal(t, PolicyType, got)
}

func TestFilterTrace_DuplicateOTLPKeys(t *testing.T) {
	unmarshalTrace := func(t *testing.T, rawJSON string) googlepolicy.TraceContext {
		t.Helper()
		var u ptrace.JSONUnmarshaler
		td, err := u.UnmarshalTraces([]byte(rawJSON))
		require.NoError(t, err)
		rs := td.ResourceSpans().At(0)
		ss := rs.ScopeSpans().At(0)
		return traceContext(ss.Spans().At(0), ss, rs)
	}

	dropSpan, err := NewPolicyFromProto(dropPolicy(
		"drop-dup-span",
		&policyv1.TraceFieldSelector{
			Target: &policyv1.TraceFieldSelector_SpanAttributePath{
				SpanAttributePath: &policyv1.AttributePath{Segments: []string{"dup_span"}},
			},
		},
		equalsString("drop_val"),
		false,
	))
	require.NoError(t, err)

	safeThenDrop := unmarshalTrace(t, `{"resourceSpans":[{"scopeSpans":[{"spans":[{"name":"s","attributes":[
		{"key":"dup_span","value":{"stringValue":"safe_val"}},
		{"key":"dup_span","value":{"stringValue":"drop_val"}}
	]}]}]}]}`)
	assert.Equal(t, googlepolicy.FilterDrop, dropSpan.FilterTrace(safeThenDrop))

	dropThenSafe := unmarshalTrace(t, `{"resourceSpans":[{"scopeSpans":[{"spans":[{"name":"s","attributes":[
		{"key":"dup_span","value":{"stringValue":"drop_val"}},
		{"key":"dup_span","value":{"stringValue":"safe_val"}}
	]}]}]}]}`)
	assert.Equal(t, googlepolicy.FilterNoMatch, dropSpan.FilterTrace(dropThenSafe))
}
