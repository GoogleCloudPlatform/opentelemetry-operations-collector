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

package logfilter

import (
	"testing"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/internal/matcher"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
)

func newTestLogBundle() (plog.LogRecord, plog.ScopeLogs, plog.ResourceLogs) {
	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	rl.Resource().Attributes().PutStr("cloud.zone", "us-central1-a")

	sl := rl.ScopeLogs().AppendEmpty()
	sl.Scope().SetName("my.library")
	sl.Scope().SetVersion("v1.2.3")
	sl.SetSchemaUrl("https://opentelemetry.io/schemas/1.24.0")
	sl.Scope().Attributes().PutStr("scope.tag", "backend")

	lr := sl.LogRecords().AppendEmpty()
	lr.Body().SetStr("hello world from service")
	lr.SetSeverityText("INFO")
	lr.SetSeverityNumber(plog.SeverityNumberInfo)
	lr.SetTraceID(pcommon.TraceID([16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}))
	lr.SetSpanID(pcommon.SpanID([8]byte{1, 2, 3, 4, 5, 6, 7, 8}))
	lr.Attributes().PutStr("http.method", "GET")
	lr.Attributes().PutInt("http.status_code", 200)
	lr.Attributes().PutDouble("latency_seconds", 1.25)
	lr.Attributes().PutBool("feature.enabled", true)
	lr.Attributes().PutEmptyBytes("binary.id").FromRaw([]byte{0x01, 0x02, 0x03})

	roles := lr.Attributes().PutEmptySlice("user.roles")
	roles.AppendEmpty().SetStr("viewer")
	roles.AppendEmpty().SetStr("admin")

	meta := lr.Attributes().PutEmptyMap("metadata")
	meta.PutStr("env", "prod")

	items := lr.Attributes().PutEmptySlice("items")
	item0 := items.AppendEmpty().SetEmptyMap()
	item0.PutStr("id", "item-001")

	return lr, sl, rl
}

func logContext(log plog.LogRecord, scope plog.ScopeLogs, res plog.ResourceLogs) googlepolicy.LogContext {
	return googlepolicy.LogContext{
		Record:            log,
		Resource:          res.Resource(),
		Scope:             scope.Scope(),
		ResourceSchemaURL: res.SchemaUrl(),
		ScopeSchemaURL:    scope.SchemaUrl(),
	}
}

func evalLog(pol *Policy, log plog.LogRecord, scope plog.ScopeLogs, res plog.ResourceLogs) googlepolicy.FilterResult {
	return pol.FilterLog(logContext(log, scope, res))
}

func matchesLog(pol *Policy, log plog.LogRecord, scope plog.ScopeLogs, res plog.ResourceLogs) bool {
	return pol.matchesContext(logContext(log, scope, res))
}

func TestPolicyValidationErrors(t *testing.T) {
	tests := []struct {
		name      string
		proto     *policyv1.LogFilterPolicy
		errExpect error
	}{
		{
			name:      "nil proto",
			proto:     nil,
			errExpect: assert.AnError,
		},
		{
			name: "missing id",
			proto: &policyv1.LogFilterPolicy{
				Id:     "",
				Action: policyv1.Action_ACTION_DROP.Enum(),
				Matchers: []*policyv1.LogMatcher{
					{
						Target: &policyv1.LogFieldSelector{
							Target: &policyv1.LogFieldSelector_RecordField{
								RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_BODY,
							},
						},
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
					},
				},
			},
			errExpect: ErrMissingID,
		},
		{
			name: "missing action",
			proto: &policyv1.LogFilterPolicy{
				Id:     "p1",
				Action: policyv1.Action_ACTION_UNSPECIFIED.Enum(),
				Matchers: []*policyv1.LogMatcher{
					{
						Target: &policyv1.LogFieldSelector{
							Target: &policyv1.LogFieldSelector_RecordField{
								RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_BODY,
							},
						},
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
					},
				},
			},
			errExpect: ErrMissingAction,
		},
		{
			name: "missing matchers",
			proto: &policyv1.LogFilterPolicy{
				Id:       "p2",
				Action:   policyv1.Action_ACTION_DROP.Enum(),
				Matchers: []*policyv1.LogMatcher{},
			},
			errExpect: ErrMissingMatchers,
		},
		{
			name: "matcher missing target",
			proto: &policyv1.LogFilterPolicy{
				Id:     "p3",
				Action: policyv1.Action_ACTION_DROP.Enum(),
				Matchers: []*policyv1.LogMatcher{
					{
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
					},
				},
			},
			errExpect: ErrMissingTarget,
		},
		{
			name: "matcher unspecified record field",
			proto: &policyv1.LogFilterPolicy{
				Id:     "p3-unspecified-record",
				Action: policyv1.Action_ACTION_DROP.Enum(),
				Matchers: []*policyv1.LogMatcher{
					{
						Target: &policyv1.LogFieldSelector{
							Target: &policyv1.LogFieldSelector_RecordField{
								RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_UNSPECIFIED,
							},
						},
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
					},
				},
			},
			errExpect: assert.AnError,
		},
		{
			name: "matcher unspecified scope field",
			proto: &policyv1.LogFilterPolicy{
				Id:     "p3-unspecified-scope",
				Action: policyv1.Action_ACTION_DROP.Enum(),
				Matchers: []*policyv1.LogMatcher{
					{
						Target: &policyv1.LogFieldSelector{
							Target: &policyv1.LogFieldSelector_ScopeField{
								ScopeField: policyv1.ScopeField_SCOPE_FIELD_UNSPECIFIED,
							},
						},
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
					},
				},
			},
			errExpect: assert.AnError,
		},
		{
			name: "matcher missing predicate",
			proto: &policyv1.LogFilterPolicy{
				Id:     "p4",
				Action: policyv1.Action_ACTION_DROP.Enum(),
				Matchers: []*policyv1.LogMatcher{
					{
						Target: &policyv1.LogFieldSelector{
							Target: &policyv1.LogFieldSelector_RecordField{
								RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_BODY,
							},
						},
					},
				},
			},
			errExpect: ErrMissingPredicate,
		},
		{
			name: "invalid action value",
			proto: &policyv1.LogFilterPolicy{
				Id:     "p6-invalid-action",
				Action: policyv1.Action(99).Enum(),
				Matchers: []*policyv1.LogMatcher{
					{
						Target:    recordFieldTarget(policyv1.LogRecordField_LOG_RECORD_FIELD_BODY),
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
					},
				},
			},
			errExpect: ErrMissingAction,
		},
		{
			name: "matcher empty target oneof",
			proto: &policyv1.LogFilterPolicy{
				Id:     "p7-empty-oneof",
				Action: policyv1.Action_ACTION_DROP.Enum(),
				Matchers: []*policyv1.LogMatcher{
					{
						Target:    &policyv1.LogFieldSelector{},
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
					},
				},
			},
			errExpect: ErrMissingTarget,
		},
		{
			name: "matcher empty log attribute path",
			proto: &policyv1.LogFilterPolicy{
				Id:     "p8-log-attr",
				Action: policyv1.Action_ACTION_DROP.Enum(),
				Matchers: []*policyv1.LogMatcher{
					{
						Target: &policyv1.LogFieldSelector{
							Target: &policyv1.LogFieldSelector_LogAttributePath{
								LogAttributePath: &policyv1.AttributePath{},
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
			proto: &policyv1.LogFilterPolicy{
				Id:     "p8-res-attr",
				Action: policyv1.Action_ACTION_DROP.Enum(),
				Matchers: []*policyv1.LogMatcher{
					{
						Target: &policyv1.LogFieldSelector{
							Target: &policyv1.LogFieldSelector_ResourceAttributePath{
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
			proto: &policyv1.LogFilterPolicy{
				Id:     "p8-scope-attr",
				Action: policyv1.Action_ACTION_DROP.Enum(),
				Matchers: []*policyv1.LogMatcher{
					{
						Target: &policyv1.LogFieldSelector{
							Target: &policyv1.LogFieldSelector_ScopeAttributePath{
								ScopeAttributePath: &policyv1.AttributePath{},
							},
						},
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
					},
				},
			},
			errExpect: assert.AnError,
		},
		{
			name: "matcher nil log attribute path",
			proto: &policyv1.LogFilterPolicy{
				Id:     "p9-nil-log-attr",
				Action: policyv1.Action_ACTION_DROP.Enum(),
				Matchers: []*policyv1.LogMatcher{
					{
						Target: &policyv1.LogFieldSelector{
							Target: &policyv1.LogFieldSelector_LogAttributePath{},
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
	log, scope, res := newTestLogBundle()

	t.Run("Action DROP matching record", func(t *testing.T) {
		pb := &policyv1.LogFilterPolicy{
			Id:     "drop-hello",
			Action: policyv1.Action_ACTION_DROP.Enum(),
			Matchers: []*policyv1.LogMatcher{
				{
					Target: &policyv1.LogFieldSelector{
						Target: &policyv1.LogFieldSelector_RecordField{
							RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_BODY,
						},
					},
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Glob{
						Glob: "hello*service",
					}},
				},
			},
		}

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.Equal(t, "drop-hello", pol.PolicyName())
		assert.Equal(t, PolicyType, pol.PolicyType())
		assert.Equal(t, googlepolicy.PolicyClassTransformation, pol.PolicyClass())
		assert.NoError(t, pol.Validate())

		assert.True(t, matchesLog(pol, log, scope, res))
		assert.Equal(t, googlepolicy.FilterDrop, evalLog(pol, log, scope, res))
	})

	t.Run("Action DROP non-matching record", func(t *testing.T) {
		pb := &policyv1.LogFilterPolicy{
			Id:     "drop-non-matching",
			Action: policyv1.Action_ACTION_DROP.Enum(),
			Matchers: []*policyv1.LogMatcher{
				{
					Target: &policyv1.LogFieldSelector{
						Target: &policyv1.LogFieldSelector_RecordField{
							RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_BODY,
						},
					},
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: &policyv1.Value{
							Kind: &policyv1.Value_StringValue{
								StringValue: "not the body",
							},
						},
					}},
				},
			},
		}

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)

		assert.False(t, matchesLog(pol, log, scope, res))
		assert.Equal(t, googlepolicy.FilterNoMatch, evalLog(pol, log, scope, res))
	})

	t.Run("Action KEEP matching record", func(t *testing.T) {
		pb := &policyv1.LogFilterPolicy{
			Id:     "keep-info",
			Action: policyv1.Action_ACTION_KEEP.Enum(),
			Matchers: []*policyv1.LogMatcher{
				{
					Target: &policyv1.LogFieldSelector{
						Target: &policyv1.LogFieldSelector_RecordField{
							RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_SEVERITY_TEXT,
						},
					},
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: &policyv1.Value{
							Kind: &policyv1.Value_StringValue{
								StringValue: "INFO",
							},
						},
					}},
				},
			},
		}

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)

		assert.True(t, matchesLog(pol, log, scope, res))
		// Matching KEEP policy evaluates to FilterKeep (exemption)
		assert.Equal(t, googlepolicy.FilterKeep, evalLog(pol, log, scope, res))
	})

	t.Run("Action KEEP non-matching record", func(t *testing.T) {
		pb := &policyv1.LogFilterPolicy{
			Id:     "keep-error-only",
			Action: policyv1.Action_ACTION_KEEP.Enum(),
			Matchers: []*policyv1.LogMatcher{
				{
					Target: &policyv1.LogFieldSelector{
						Target: &policyv1.LogFieldSelector_RecordField{
							RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_SEVERITY_TEXT,
						},
					},
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: &policyv1.Value{
							Kind: &policyv1.Value_StringValue{
								StringValue: "ERROR",
							},
						},
					}},
				},
			},
		}

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)

		assert.False(t, matchesLog(pol, log, scope, res))
		// Non-matching KEEP policy evaluates to FilterNoMatch (does not prune non-matching records)
		assert.Equal(t, googlepolicy.FilterNoMatch, evalLog(pol, log, scope, res))
	})

	t.Run("Multiple matchers AND semantics", func(t *testing.T) {
		pb := &policyv1.LogFilterPolicy{
			Id:     "and-matchers",
			Action: policyv1.Action_ACTION_DROP.Enum(),
			Matchers: []*policyv1.LogMatcher{
				{
					Target: &policyv1.LogFieldSelector{
						Target: &policyv1.LogFieldSelector_LogAttributePath{
							LogAttributePath: &policyv1.AttributePath{
								Segments: []string{"http.method"},
							},
						},
					},
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: &policyv1.Value{
							Kind: &policyv1.Value_StringValue{
								StringValue: "GET",
							},
						},
					}},
				},
				{
					Target: &policyv1.LogFieldSelector{
						Target: &policyv1.LogFieldSelector_LogAttributePath{
							LogAttributePath: &policyv1.AttributePath{
								Segments: []string{"http.status_code"},
							},
						},
					},
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: &policyv1.Value{
							Kind: &policyv1.Value_IntValue{
								IntValue: 200,
							},
						},
					}},
				},
			},
		}

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.True(t, matchesLog(pol, log, scope, res))

		// If one matcher does not match, the entire policy should not match
		pb.Matchers[1].Predicate = &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
			Equality: &policyv1.Value{
				Kind: &policyv1.Value_IntValue{
					IntValue: 500,
				},
			},
		}}
		pol2, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.False(t, matchesLog(pol2, log, scope, res))
	})

	t.Run("Negate matcher", func(t *testing.T) {
		pb := &policyv1.LogFilterPolicy{
			Id:     "negate-test",
			Action: policyv1.Action_ACTION_DROP.Enum(),
			Matchers: []*policyv1.LogMatcher{
				{
					Target: &policyv1.LogFieldSelector{
						Target: &policyv1.LogFieldSelector_LogAttributePath{
							LogAttributePath: &policyv1.AttributePath{
								Segments: []string{"http.method"},
							},
						},
					},
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: &policyv1.Value{
							Kind: &policyv1.Value_StringValue{
								StringValue: "POST", // does not match GET
							},
						},
					}},
					Negated: true, // negated -> true
				},
			},
		}

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.True(t, matchesLog(pol, log, scope, res))
	})

	t.Run("Resource and Scope selectors", func(t *testing.T) {
		pb := &policyv1.LogFilterPolicy{
			Id:     "res-scope-test",
			Action: policyv1.Action_ACTION_DROP.Enum(),
			Matchers: []*policyv1.LogMatcher{
				{
					Target: &policyv1.LogFieldSelector{
						Target: &policyv1.LogFieldSelector_ResourceAttributePath{
							ResourceAttributePath: &policyv1.AttributePath{
								Segments: []string{"cloud.zone"},
							},
						},
					},
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: &policyv1.Value{
							Kind: &policyv1.Value_StringValue{
								StringValue: "us-central1-a",
							},
						},
					}},
				},
				{
					Target: &policyv1.LogFieldSelector{
						Target: &policyv1.LogFieldSelector_ScopeAttributePath{
							ScopeAttributePath: &policyv1.AttributePath{
								Segments: []string{"scope.tag"},
							},
						},
					},
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: &policyv1.Value{
							Kind: &policyv1.Value_StringValue{
								StringValue: "backend",
							},
						},
					}},
				},
				{
					Target: &policyv1.LogFieldSelector{
						Target: &policyv1.LogFieldSelector_ScopeField{
							ScopeField: policyv1.ScopeField_SCOPE_FIELD_NAME,
						},
					},
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: &policyv1.Value{
							Kind: &policyv1.Value_StringValue{
								StringValue: "my.library",
							},
						},
					}},
				},
				{
					Target: &policyv1.LogFieldSelector{
						Target: &policyv1.LogFieldSelector_ScopeField{
							ScopeField: policyv1.ScopeField_SCOPE_FIELD_VERSION,
						},
					},
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: &policyv1.Value{
							Kind: &policyv1.Value_StringValue{
								StringValue: "v1.2.3",
							},
						},
					}},
				},
				{
					Target: &policyv1.LogFieldSelector{
						Target: &policyv1.LogFieldSelector_ScopeField{
							ScopeField: policyv1.ScopeField_SCOPE_FIELD_SCHEMA_URL,
						},
					},
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: &policyv1.Value{
							Kind: &policyv1.Value_StringValue{
								StringValue: "https://opentelemetry.io/schemas/1.24.0",
							},
						},
					}},
				},
			},
		}

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.True(t, matchesLog(pol, log, scope, res))
	})

	t.Run("Severity number, trace ID, span ID selectors", func(t *testing.T) {
		pb := &policyv1.LogFilterPolicy{
			Id:     "ids-test",
			Action: policyv1.Action_ACTION_DROP.Enum(),
			Matchers: []*policyv1.LogMatcher{
				{
					Target: &policyv1.LogFieldSelector{
						Target: &policyv1.LogFieldSelector_RecordField{
							RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_SEVERITY_NUMBER,
						},
					},
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: &policyv1.Value{
							Kind: &policyv1.Value_IntValue{
								IntValue: 9, // SeverityNumberInfo = 9
							},
						},
					}},
				},
				{
					Target: &policyv1.LogFieldSelector{
						Target: &policyv1.LogFieldSelector_RecordField{
							RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_TRACE_ID,
						},
					},
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
				},
				{
					Target: &policyv1.LogFieldSelector{
						Target: &policyv1.LogFieldSelector_RecordField{
							RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_SPAN_ID,
						},
					},
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
				},
			},
		}

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.True(t, matchesLog(pol, log, scope, res))
	})

	t.Run("Typed attribute matchers and AttributePath traversal", func(t *testing.T) {
		// Test bool, double, bytes, and nested map traversal
		pb := &policyv1.LogFilterPolicy{
			Id:     "typed-test",
			Action: policyv1.Action_ACTION_DROP.Enum(),
			Matchers: []*policyv1.LogMatcher{
				{
					Target: &policyv1.LogFieldSelector{
						Target: &policyv1.LogFieldSelector_LogAttributePath{
							LogAttributePath: &policyv1.AttributePath{Segments: []string{"feature.enabled"}},
						},
					},
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: &policyv1.Value{Kind: &policyv1.Value_BoolValue{BoolValue: true}},
					}},
				},
				{
					Target: &policyv1.LogFieldSelector{
						Target: &policyv1.LogFieldSelector_LogAttributePath{
							LogAttributePath: &policyv1.AttributePath{Segments: []string{"latency_seconds"}},
						},
					},
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: &policyv1.Value{Kind: &policyv1.Value_DoubleValue{DoubleValue: 1.25}},
					}},
				},
				{
					Target: &policyv1.LogFieldSelector{
						Target: &policyv1.LogFieldSelector_LogAttributePath{
							LogAttributePath: &policyv1.AttributePath{Segments: []string{"binary.id"}},
						},
					},
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: &policyv1.Value{Kind: &policyv1.Value_BytesValue{BytesValue: []byte{0x01, 0x02, 0x03}}},
					}},
				},
				{
					Target: &policyv1.LogFieldSelector{
						Target: &policyv1.LogFieldSelector_LogAttributePath{
							LogAttributePath: &policyv1.AttributePath{Segments: []string{"metadata", "env"}},
						},
					},
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: "prod"}},
					}},
				},
			},
		}

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.True(t, matchesLog(pol, log, scope, res))
	})

	t.Run("Numeric comparisons (gt, gte, lt, lte)", func(t *testing.T) {
		// http.status_code is 200, latency_seconds is 1.25, SeverityNumber is 9
		pb := &policyv1.LogFilterPolicy{
			Id:     "numeric-test",
			Action: policyv1.Action_ACTION_DROP.Enum(),
			Matchers: []*policyv1.LogMatcher{
				{
					Target: &policyv1.LogFieldSelector{
						Target: &policyv1.LogFieldSelector_LogAttributePath{
							LogAttributePath: &policyv1.AttributePath{Segments: []string{"http.status_code"}},
						},
					},
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_InclusiveMinimum{
						InclusiveMinimum: &policyv1.NumericValue{Kind: &policyv1.NumericValue_IntValue{IntValue: 200}},
					}},
				},
				{
					Target: &policyv1.LogFieldSelector{
						Target: &policyv1.LogFieldSelector_LogAttributePath{
							LogAttributePath: &policyv1.AttributePath{Segments: []string{"http.status_code"}},
						},
					},
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_ExclusiveMaximum{
						ExclusiveMaximum: &policyv1.NumericValue{Kind: &policyv1.NumericValue_IntValue{IntValue: 300}},
					}},
				},
				{
					Target: &policyv1.LogFieldSelector{
						Target: &policyv1.LogFieldSelector_LogAttributePath{
							LogAttributePath: &policyv1.AttributePath{Segments: []string{"latency_seconds"}},
						},
					},
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_ExclusiveMinimum{
						ExclusiveMinimum: &policyv1.NumericValue{Kind: &policyv1.NumericValue_DoubleValue{DoubleValue: 1.0}},
					}},
				},
				{
					Target: &policyv1.LogFieldSelector{
						Target: &policyv1.LogFieldSelector_RecordField{
							RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_SEVERITY_NUMBER,
						},
					},
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_InclusiveMaximum{
						InclusiveMaximum: &policyv1.NumericValue{Kind: &policyv1.NumericValue_IntValue{IntValue: 9}},
					}},
				},
			},
		}

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.True(t, matchesLog(pol, log, scope, res))
	})

	t.Run("Contains predicate (list membership, string substring, bytes)", func(t *testing.T) {
		pb := &policyv1.LogFilterPolicy{
			Id:     "contains-test",
			Action: policyv1.Action_ACTION_DROP.Enum(),
			Matchers: []*policyv1.LogMatcher{
				// Array membership: user.roles contains "admin"
				{
					Target: &policyv1.LogFieldSelector{
						Target: &policyv1.LogFieldSelector_LogAttributePath{
							LogAttributePath: &policyv1.AttributePath{Segments: []string{"user.roles"}},
						},
					},
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Containment{
						Containment: &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: "admin"}},
					}},
				},
				// Substring: body contains "world from"
				{
					Target: &policyv1.LogFieldSelector{
						Target: &policyv1.LogFieldSelector_RecordField{
							RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_BODY,
						},
					},
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Containment{
						Containment: &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: "world from"}},
					}},
				},
				// Bytes subsequence: binary.id contains [0x02, 0x03]
				{
					Target: &policyv1.LogFieldSelector{
						Target: &policyv1.LogFieldSelector_LogAttributePath{
							LogAttributePath: &policyv1.AttributePath{Segments: []string{"binary.id"}},
						},
					},
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Containment{
						Containment: &policyv1.Value{Kind: &policyv1.Value_BytesValue{BytesValue: []byte{0x02, 0x03}}},
					}},
				},
			},
		}

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.True(t, matchesLog(pol, log, scope, res))

		// Non-matching list item
		pb.Matchers[0].Predicate = &policyv1.Predicate{Kind: &policyv1.Predicate_Containment{
			Containment: &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: "superadmin"}},
		}}
		pol2, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.False(t, matchesLog(pol2, log, scope, res))
	})
}

func TestDriverLoadPolicy(t *testing.T) {
	raw := map[string]any{
		"type":   "log_filter",
		"id":     "loaded-via-driver",
		"action": "ACTION_DROP",
		"matchers": []any{
			map[string]any{
				"target": map[string]any{
					"record_field": "LOG_RECORD_FIELD_BODY",
				},
				"predicate": map[string]any{
					"equality": map[string]any{
						"string_value": "drop this line",
					},
				},
			},
		},
	}

	p, err := googlepolicy.LoadPolicy("log_filter", raw)
	require.NoError(t, err)
	assert.Equal(t, "loaded-via-driver", p.PolicyName())
	assert.Equal(t, googlepolicy.PolicyClassTransformation, p.PolicyClass())

	lrf, ok := p.(googlepolicy.LogFilterPolicyEvaluator)
	require.True(t, ok)

	log, scope, res := newTestLogBundle()
	log.Body().SetStr("drop this line")
	ctx := googlepolicy.LogContext{
		Record:            log,
		Resource:          res.Resource(),
		Scope:             scope.Scope(),
		ResourceSchemaURL: res.SchemaUrl(),
		ScopeSchemaURL:    scope.SchemaUrl(),
	}
	assert.Equal(t, googlepolicy.FilterDrop, lrf.FilterLog(ctx))

	log.Body().SetStr("keep this line")
	assert.Equal(t, googlepolicy.FilterNoMatch, lrf.FilterLog(ctx))
}

// --- Helpers for the table-driven tests below, mirroring the conventions used
// by the tracefilter and metricfilter test suites. ---

func recordFieldTarget(f policyv1.LogRecordField) *policyv1.LogFieldSelector {
	return &policyv1.LogFieldSelector{
		Target: &policyv1.LogFieldSelector_RecordField{RecordField: f},
	}
}

func scopeFieldTarget(f policyv1.ScopeField) *policyv1.LogFieldSelector {
	return &policyv1.LogFieldSelector{
		Target: &policyv1.LogFieldSelector_ScopeField{ScopeField: f},
	}
}

func logAttrTarget(path ...string) *policyv1.LogFieldSelector {
	return &policyv1.LogFieldSelector{
		Target: &policyv1.LogFieldSelector_LogAttributePath{
			LogAttributePath: &policyv1.AttributePath{Segments: path},
		},
	}
}

func resourceAttrTarget(path ...string) *policyv1.LogFieldSelector {
	return &policyv1.LogFieldSelector{
		Target: &policyv1.LogFieldSelector_ResourceAttributePath{
			ResourceAttributePath: &policyv1.AttributePath{Segments: path},
		},
	}
}

func scopeAttrTarget(path ...string) *policyv1.LogFieldSelector {
	return &policyv1.LogFieldSelector{
		Target: &policyv1.LogFieldSelector_ScopeAttributePath{
			ScopeAttributePath: &policyv1.AttributePath{Segments: path},
		},
	}
}

func equalsString(s string) *policyv1.Predicate {
	return &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
		Equality: &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: s}},
	}}
}

func equalsInt(n int64) *policyv1.Predicate {
	return &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
		Equality: &policyv1.Value{Kind: &policyv1.Value_IntValue{IntValue: n}},
	}}
}

func equalsDouble(f float64) *policyv1.Predicate {
	return &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
		Equality: &policyv1.Value{Kind: &policyv1.Value_DoubleValue{DoubleValue: f}},
	}}
}

func equalsBool(b bool) *policyv1.Predicate {
	return &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
		Equality: &policyv1.Value{Kind: &policyv1.Value_BoolValue{BoolValue: b}},
	}}
}

func equalsBytes(b []byte) *policyv1.Predicate {
	return &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
		Equality: &policyv1.Value{Kind: &policyv1.Value_BytesValue{BytesValue: b}},
	}}
}

func containsString(s string) *policyv1.Predicate {
	return &policyv1.Predicate{Kind: &policyv1.Predicate_Containment{
		Containment: &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: s}},
	}}
}

func containsBytes(b []byte) *policyv1.Predicate {
	return &policyv1.Predicate{Kind: &policyv1.Predicate_Containment{
		Containment: &policyv1.Value{Kind: &policyv1.Value_BytesValue{BytesValue: b}},
	}}
}

// dropPolicy builds a single-matcher ACTION_DROP policy around target/predicate.
func dropPolicy(id string, target *policyv1.LogFieldSelector, predicate *policyv1.Predicate, negate bool) *policyv1.LogFilterPolicy {
	return &policyv1.LogFilterPolicy{
		Id:     id,
		Action: policyv1.Action_ACTION_DROP.Enum(),
		Matchers: []*policyv1.LogMatcher{
			{
				Target:    target,
				Predicate: predicate,
				Negated:   negate,
			},
		},
	}
}

// mustDropPolicy compiles a single-matcher ACTION_DROP policy or fails the test.
func mustDropPolicy(t *testing.T, id string, target *policyv1.LogFieldSelector, predicate *policyv1.Predicate, negate bool) *Policy {
	t.Helper()
	pol, err := NewPolicyFromProto(dropPolicy(id, target, predicate, negate))
	require.NoError(t, err)
	return pol
}

// mustExtract compiles a selector into its target extractor, so tests can probe
// the (value, exists) pair directly instead of inferring it from a predicate.
func mustExtract(t *testing.T, target *policyv1.LogFieldSelector) matcher.LogTargetExtractor {
	t.Helper()
	extract, err := matcher.CompileLogExtractor(target)
	require.NoError(t, err)
	return extract
}

func TestPolicyMetadata(t *testing.T) {
	pb := dropPolicy(
		"metadata-policy",
		recordFieldTarget(policyv1.LogRecordField_LOG_RECORD_FIELD_BODY),
		&policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
		false,
	)
	pol, err := NewPolicyFromProto(pb)
	require.NoError(t, err)

	assert.Equal(t, "metadata-policy", pol.PolicyName())
	assert.Equal(t, PolicyType, pol.PolicyType())
	assert.Equal(t, googlepolicy.PolicyClassTransformation, pol.PolicyClass())
	assert.Equal(t, []googlepolicy.Signal{googlepolicy.SignalLogs}, pol.TargetSignals())
	assert.Equal(t, policyv1.Action_ACTION_DROP, pol.Action())
	assert.NoError(t, pol.Validate())

	// Proto() hands back the very message the policy was compiled from, which
	// is what the registry relies on to re-serialize an active policy set.
	got, ok := pol.Proto().(*policyv1.LogFilterPolicy)
	require.True(t, ok)
	assert.Same(t, pb, got)
}

// TestDriverLoadsFromProto covers the path a policy delivered over xDS takes:
// the registered driver is handed the decoded message and compiles it, with no
// serialization in between. The proto reaching the constructor unchanged is the
// property that matters -- it is what makes the round trip removable.
func TestDriverLoadsFromProto(t *testing.T) {
	pb := dropPolicy("from-proto", recordFieldTarget(policyv1.LogRecordField_LOG_RECORD_FIELD_BODY), equalsString("drop me"), false)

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
	_, err := driver.LoadPolicyProto(&policyv1.MetricFilterPolicy{Id: "wrong-signal"})

	require.ErrorIs(t, err, googlepolicy.ErrPolicyProtoMismatch)
}

// TestValidateNilProto covers the defensive nil-proto arm of Validate. A Policy
// can only reach this state by being constructed directly (NewPolicyFromProto
// rejects a nil proto up front), so the guard is exercised in-package.
func TestValidateNilProto(t *testing.T) {
	assert.ErrorIs(t, (&Policy{}).Validate(), ErrNilProto)
}

// TestFilterLogUnknownActionFailsClosed covers the defensive default arm of
// FilterLog. NewPolicyFromProto rejects any action other than KEEP/DROP, so
// the only way in is direct construction; the contract being pinned is that an
// unrecognized action degrades to FilterNoMatch (telemetry passes through)
// instead of silently dropping records.
func TestFilterLogUnknownActionFailsClosed(t *testing.T) {
	pol := &Policy{
		proto: &policyv1.LogFilterPolicy{
			Id:     "unknown-action",
			Action: policyv1.Action(99).Enum(),
		},
	}
	// No matchers => matchesContext is vacuously true, so evaluation reaches
	// the action switch.
	log, scope, res := newTestLogBundle()
	require.True(t, matchesLog(pol, log, scope, res))
	assert.Equal(t, googlepolicy.FilterNoMatch, evalLog(pol, log, scope, res))
}

// TestLogBodyValueTypes pins LOG_RECORD_FIELD_BODY across every pcommon value
// type a body can carry. Scalars surface as their plain Go counterparts, slices
// as []any (so `contains` means membership), and maps return a non-string
// pcommon.Map so scalar/string predicates evaluate to false while existence is
// true.
func TestLogBodyValueTypes(t *testing.T) {
	scope := plog.NewScopeLogs()
	res := plog.NewResourceLogs()
	bodyTarget := recordFieldTarget(policyv1.LogRecordField_LOG_RECORD_FIELD_BODY)

	expectedMapBody := pcommon.NewMap()
	expectedMapBody.PutStr("env", "prod")

	tests := []struct {
		name       string
		setBody    func(pcommon.Value)
		wantValue  any
		wantExists bool
		predicate  *policyv1.Predicate
		wantMatch  bool
	}{
		{
			name:       "string body",
			setBody:    func(v pcommon.Value) { v.SetStr("hello world") },
			wantValue:  "hello world",
			wantExists: true,
			predicate:  equalsString("hello world"),
			wantMatch:  true,
		},
		{
			name:       "int body",
			setBody:    func(v pcommon.Value) { v.SetInt(42) },
			wantValue:  int64(42),
			wantExists: true,
			predicate:  equalsInt(42),
			wantMatch:  true,
		},
		{
			name:       "double body",
			setBody:    func(v pcommon.Value) { v.SetDouble(1.25) },
			wantValue:  1.25,
			wantExists: true,
			predicate:  equalsDouble(1.25),
			wantMatch:  true,
		},
		{
			name:       "bool body",
			setBody:    func(v pcommon.Value) { v.SetBool(true) },
			wantValue:  true,
			wantExists: true,
			predicate:  equalsBool(true),
			wantMatch:  true,
		},
		{
			name:       "bytes body",
			setBody:    func(v pcommon.Value) { v.SetEmptyBytes().FromRaw([]byte{0x01, 0x02, 0x03}) },
			wantValue:  []byte{0x01, 0x02, 0x03},
			wantExists: true,
			predicate:  equalsBytes([]byte{0x01, 0x02, 0x03}),
			wantMatch:  true,
		},
		{
			name: "bytes body contains subsequence",
			setBody: func(v pcommon.Value) {
				v.SetEmptyBytes().FromRaw([]byte{0x01, 0x02, 0x03})
			},
			wantValue:  []byte{0x01, 0x02, 0x03},
			wantExists: true,
			predicate:  containsBytes([]byte{0x02, 0x03}),
			wantMatch:  true,
		},
		{
			name: "slice body",
			setBody: func(v pcommon.Value) {
				s := v.SetEmptySlice()
				s.AppendEmpty().SetStr("viewer")
				s.AppendEmpty().SetStr("admin")
			},
			wantValue:  []any{"viewer", "admin"},
			wantExists: true,
			predicate:  containsString("admin"),
			wantMatch:  true,
		},
		{
			name: "slice body non-member",
			setBody: func(v pcommon.Value) {
				s := v.SetEmptySlice()
				s.AppendEmpty().SetStr("viewer")
			},
			wantValue:  []any{"viewer"},
			wantExists: true,
			predicate:  containsString("admin"),
			wantMatch:  false,
		},
		{
			name: "map body exists",
			setBody: func(v pcommon.Value) {
				v.SetEmptyMap().PutStr("env", "prod")
			},
			wantValue:  expectedMapBody,
			wantExists: true,
			predicate:  &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
			wantMatch:  true,
		},
		{
			name: "map body does not match string containment",
			setBody: func(v pcommon.Value) {
				v.SetEmptyMap().PutStr("env", "prod")
			},
			wantValue:  expectedMapBody,
			wantExists: true,
			predicate:  containsString(`"env":"prod"`),
			wantMatch:  false,
		},
		{
			name: "map body does not match string equality",
			setBody: func(v pcommon.Value) {
				v.SetEmptyMap().PutStr("env", "prod")
			},
			wantValue:  expectedMapBody,
			wantExists: true,
			predicate:  equalsString(`{"env":"prod"}`),
			wantMatch:  false,
		},
		{
			name: "map body does not match glob",
			setBody: func(v pcommon.Value) {
				v.SetEmptyMap().PutStr("env", "prod")
			},
			wantValue:  expectedMapBody,
			wantExists: true,
			predicate:  &policyv1.Predicate{Kind: &policyv1.Predicate_Glob{Glob: "*"}},
			wantMatch:  false,
		},
		{
			name:       "empty slice body",
			setBody:    func(v pcommon.Value) { v.SetEmptySlice() },
			wantValue:  []any{},
			wantExists: true,
			predicate:  &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
			wantMatch:  true,
		},
		{
			name:       "unset body reports absent",
			setBody:    func(pcommon.Value) {},
			wantValue:  nil,
			wantExists: false,
			predicate:  &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
			wantMatch:  false,
		},
		{
			name:       "empty string body reports absent",
			setBody:    func(v pcommon.Value) { v.SetStr("") },
			wantValue:  nil,
			wantExists: false,
			predicate:  &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
			wantMatch:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lr := plog.NewLogRecord()
			tt.setBody(lr.Body())

			val, exists := mustExtract(t, bodyTarget)(logContext(lr, scope, res))
			assert.Equal(t, tt.wantExists, exists)
			assert.Equal(t, tt.wantValue, val)

			pol := mustDropPolicy(t, "body-"+tt.name, bodyTarget, tt.predicate, false)
			assert.Equal(t, tt.wantMatch, matchesLog(pol, lr, scope, res))
		})
	}
}

// TestUnsetStringFieldsReportAbsent verifies that first-class string fields
// lacking presence tracking report (nil, false) when empty/unset, ensuring that
// permissive globs (e.g., `*`) or `equals: ""` do not
// falsely match and drop log records with unset severity text or empty string bodies.
func TestUnsetStringFieldsReportAbsent(t *testing.T) {
	scope := plog.NewScopeLogs()
	res := plog.NewResourceLogs()

	tests := []struct {
		name  string
		field policyv1.LogRecordField
		setup func(plog.LogRecord)
	}{
		{
			name:  "empty string body",
			field: policyv1.LogRecordField_LOG_RECORD_FIELD_BODY,
			setup: func(lr plog.LogRecord) { lr.Body().SetStr("") },
		},
		{
			name:  "empty severity text",
			field: policyv1.LogRecordField_LOG_RECORD_FIELD_SEVERITY_TEXT,
			setup: func(plog.LogRecord) {},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lr := plog.NewLogRecord()
			tt.setup(lr)
			target := recordFieldTarget(tt.field)

			val, exists := mustExtract(t, target)(logContext(lr, scope, res))
			assert.False(t, exists, "unset string field must report exists=false")
			assert.Nil(t, val, "unset string field must report nil value so value predicates do not falsely match")

			// exists is false ...
			existsPol := mustDropPolicy(t, "exists-"+tt.name, target, &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}}, false)
			assert.False(t, matchesLog(existsPol, lr, scope, res))
			assert.Equal(t, googlepolicy.FilterNoMatch, evalLog(existsPol, lr, scope, res))

			// ... which makes `exists` + negate the "field is unset" selector.
			negatedPol := mustDropPolicy(t, "not-exists-"+tt.name, target, &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}}, true)
			assert.True(t, matchesLog(negatedPol, lr, scope, res))
			assert.Equal(t, googlepolicy.FilterDrop, evalLog(negatedPol, lr, scope, res))

			// Value predicates (equals "", glob "", glob *) must NOT match.
			for _, predCase := range []struct {
				name string
				pred *policyv1.Predicate
			}{
				{"equals empty", equalsString("")},
				{"glob empty", &policyv1.Predicate{Kind: &policyv1.Predicate_Glob{Glob: ""}}},
				{"glob permissive", &policyv1.Predicate{Kind: &policyv1.Predicate_Glob{Glob: "*"}}},
			} {
				pol := mustDropPolicy(t, predCase.name+"-"+tt.name, target, predCase.pred, false)
				assert.False(t, matchesLog(pol, lr, scope, res), "%s must not match unset %s", predCase.name, tt.name)
				assert.Equal(t, googlepolicy.FilterNoMatch, evalLog(pol, lr, scope, res))
			}
		})
	}
}

func TestUnsetSeverityNumberReportsAbsent(t *testing.T) {
	scope := plog.NewScopeLogs()
	res := plog.NewResourceLogs()
	lr := plog.NewLogRecord()
	require.Equal(t, plog.SeverityNumberUnspecified, lr.SeverityNumber())

	target := recordFieldTarget(policyv1.LogRecordField_LOG_RECORD_FIELD_SEVERITY_NUMBER)
	val, exists := mustExtract(t, target)(logContext(lr, scope, res))
	assert.False(t, exists, "unset severity number must report exists=false")
	assert.Nil(t, val, "unset severity number must report nil value so range predicates do not falsely match")

	// exists is false
	existsPol := mustDropPolicy(t, "sev-exists", target, &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}}, false)
	assert.False(t, matchesLog(existsPol, lr, scope, res))
	assert.Equal(t, googlepolicy.FilterNoMatch, evalLog(existsPol, lr, scope, res))

	// exists + negate is true (matches logs without severity set)
	notExistsPol := mustDropPolicy(t, "sev-not-exists", target, &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}}, true)
	assert.True(t, matchesLog(notExistsPol, lr, scope, res))
	assert.Equal(t, googlepolicy.FilterDrop, evalLog(notExistsPol, lr, scope, res))

	// equals: 0 does NOT match (value is nil/absent, not numeric 0)
	equalsZeroPol := mustDropPolicy(t, "sev-equals-0", target, equalsInt(0), false)
	assert.False(t, matchesLog(equalsZeroPol, lr, scope, res))
	assert.Equal(t, googlepolicy.FilterNoMatch, evalLog(equalsZeroPol, lr, scope, res))

	// Crucially: exclusive_maximum: 9 (drop debug/trace logs below INFO) does NOT drop logs that have no severity number set!
	dropDebugPol := mustDropPolicy(t, "drop-below-info", target, &policyv1.Predicate{Kind: &policyv1.Predicate_ExclusiveMaximum{
		ExclusiveMaximum: &policyv1.NumericValue{Kind: &policyv1.NumericValue_IntValue{IntValue: 9}},
	}}, false)
	assert.False(t, matchesLog(dropDebugPol, lr, scope, res), "exclusive_maximum: 9 must not match unset severity")
	assert.Equal(t, googlepolicy.FilterNoMatch, evalLog(dropDebugPol, lr, scope, res))

	// Whereas a log with SeverityNumberDebug (5) IS dropped by exclusive_maximum: 9
	debugLog := plog.NewLogRecord()
	debugLog.SetSeverityNumber(plog.SeverityNumberDebug)
	assert.True(t, matchesLog(dropDebugPol, debugLog, scope, res), "exclusive_maximum: 9 must match SeverityNumberDebug (5)")
	assert.Equal(t, googlepolicy.FilterDrop, evalLog(dropDebugPol, debugLog, scope, res))
}

// TestIDFieldsMatchHexOnly pins the representation of the native
// pcommon.TraceID / pcommon.SpanID returned by the ID extractors: string
// predicates see the 32/16-character lowercase hex spelling required by
// common_policy_types.proto, while bytes_value predicates evaluate to false.
func TestIDFieldsMatchHexOnly(t *testing.T) {
	log, scope, res := newTestLogBundle()

	const (
		traceIDHex = "0102030405060708090a0b0c0d0e0f10"
		spanIDHex  = "0102030405060708"
	)
	traceIDBytes := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	spanIDBytes := []byte{1, 2, 3, 4, 5, 6, 7, 8}

	tests := []struct {
		name      string
		field     policyv1.LogRecordField
		predicate *policyv1.Predicate
		want      bool
	}{
		{
			name:      "trace id equals hex string",
			field:     policyv1.LogRecordField_LOG_RECORD_FIELD_TRACE_ID,
			predicate: equalsString(traceIDHex),
			want:      true,
		},
		{
			name:      "trace id glob on hex string",
			field:     policyv1.LogRecordField_LOG_RECORD_FIELD_TRACE_ID,
			predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Glob{Glob: "0102*0f10"}},
			want:      true,
		},
		{
			name:      "trace id contains hex substring",
			field:     policyv1.LogRecordField_LOG_RECORD_FIELD_TRACE_ID,
			predicate: containsString("090a0b0c"),
			want:      true,
		},
		{
			name:      "trace id equals raw bytes does not match",
			field:     policyv1.LogRecordField_LOG_RECORD_FIELD_TRACE_ID,
			predicate: equalsBytes(traceIDBytes),
			want:      false,
		},
		{
			name:      "trace id contains raw byte subsequence does not match",
			field:     policyv1.LogRecordField_LOG_RECORD_FIELD_TRACE_ID,
			predicate: containsBytes([]byte{0x03, 0x04, 0x05}),
			want:      false,
		},
		{
			name:      "trace id wrong hex string",
			field:     policyv1.LogRecordField_LOG_RECORD_FIELD_TRACE_ID,
			predicate: equalsString("ffffffffffffffffffffffffffffffff"),
			want:      false,
		},
		{
			name:      "span id equals hex string",
			field:     policyv1.LogRecordField_LOG_RECORD_FIELD_SPAN_ID,
			predicate: equalsString(spanIDHex),
			want:      true,
		},
		{
			name:      "span id glob on hex string",
			field:     policyv1.LogRecordField_LOG_RECORD_FIELD_SPAN_ID,
			predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Glob{Glob: "0102030405060708"}},
			want:      true,
		},
		{
			name:      "span id equals raw bytes does not match",
			field:     policyv1.LogRecordField_LOG_RECORD_FIELD_SPAN_ID,
			predicate: equalsBytes(spanIDBytes),
			want:      false,
		},
		{
			name:      "span id contains raw byte subsequence does not match",
			field:     policyv1.LogRecordField_LOG_RECORD_FIELD_SPAN_ID,
			predicate: containsBytes([]byte{0x06, 0x07, 0x08}),
			want:      false,
		},
		{
			name:      "span id wrong raw bytes",
			field:     policyv1.LogRecordField_LOG_RECORD_FIELD_SPAN_ID,
			predicate: equalsBytes([]byte{0xff, 0xff}),
			want:      false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pol := mustDropPolicy(t, "id-"+tt.name, recordFieldTarget(tt.field), tt.predicate, false)
			assert.Equal(t, tt.want, matchesLog(pol, log, scope, res))
		})
	}
}

// TestZeroIDsReportAbsent covers log records emitted outside a trace: both ID
// extractors return ("", false) so `existence` reports false while string
// predicates match against the empty string `""` (matching parent_span_id and
// the upstream OpenTelemetry policy specification).
func TestZeroIDsReportAbsent(t *testing.T) {
	lr := plog.NewLogRecord()
	lr.Body().SetStr("no ids here")
	scope := plog.NewScopeLogs()
	res := plog.NewResourceLogs()

	fields := []policyv1.LogRecordField{
		policyv1.LogRecordField_LOG_RECORD_FIELD_TRACE_ID,
		policyv1.LogRecordField_LOG_RECORD_FIELD_SPAN_ID,
	}

	for _, field := range fields {
		target := recordFieldTarget(field)

		t.Run(field.String()+" extracts empty string with exists=false", func(t *testing.T) {
			val, exists := mustExtract(t, target)(logContext(lr, scope, res))
			assert.False(t, exists)
			assert.Equal(t, "", val)
		})

		t.Run(field.String()+" exists is false", func(t *testing.T) {
			pol := mustDropPolicy(t, "exists-"+field.String(), target, &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}}, false)
			assert.False(t, matchesLog(pol, lr, scope, res))
			assert.Equal(t, googlepolicy.FilterNoMatch, evalLog(pol, lr, scope, res))
		})

		t.Run(field.String()+" exists negated is true", func(t *testing.T) {
			pol := mustDropPolicy(t, "not-exists-"+field.String(), target, &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}}, true)
			assert.True(t, matchesLog(pol, lr, scope, res))
			assert.Equal(t, googlepolicy.FilterDrop, evalLog(pol, lr, scope, res))
		})

		t.Run(field.String()+" matches empty string on string predicates", func(t *testing.T) {
			pol := mustDropPolicy(t, "zero-equals-"+field.String(), target, equalsString(""), false)
			assert.True(t, matchesLog(pol, lr, scope, res))

			globPol := mustDropPolicy(t, "zero-glob-"+field.String(), target, &policyv1.Predicate{Kind: &policyv1.Predicate_Glob{Glob: ""}}, false)
			assert.True(t, matchesLog(globPol, lr, scope, res))

			containsPol := mustDropPolicy(t, "zero-contains-"+field.String(), target, containsString(""), false)
			assert.True(t, matchesLog(containsPol, lr, scope, res))

			nonEmptyPol := mustDropPolicy(t, "zero-non-empty-"+field.String(), target, equalsString("0000000000000000"), false)
			assert.False(t, matchesLog(nonEmptyPol, lr, scope, res))
		})
	}
}

// TestEmptyContextFields drives every selector against a zero-valued
// LogContext, where Record, Resource and Scope are all unset pdata handles.
// Each extractor must report the target as absent rather than dereferencing a
// nil pdata struct and panicking.
func TestEmptyContextFields(t *testing.T) {
	tests := []struct {
		name   string
		target *policyv1.LogFieldSelector
	}{
		{name: "body", target: recordFieldTarget(policyv1.LogRecordField_LOG_RECORD_FIELD_BODY)},
		{name: "severity text", target: recordFieldTarget(policyv1.LogRecordField_LOG_RECORD_FIELD_SEVERITY_TEXT)},
		{name: "severity number", target: recordFieldTarget(policyv1.LogRecordField_LOG_RECORD_FIELD_SEVERITY_NUMBER)},
		{name: "trace id", target: recordFieldTarget(policyv1.LogRecordField_LOG_RECORD_FIELD_TRACE_ID)},
		{name: "span id", target: recordFieldTarget(policyv1.LogRecordField_LOG_RECORD_FIELD_SPAN_ID)},
		{name: "log attribute", target: logAttrTarget("http.method")},
		{name: "resource attribute", target: resourceAttrTarget("cloud.zone")},
		{name: "scope attribute", target: scopeAttrTarget("scope.tag")},
		{name: "scope name", target: scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_NAME)},
		{name: "scope version", target: scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_VERSION)},
		{name: "scope schema url", target: scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_SCHEMA_URL)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			val, exists := mustExtract(t, tt.target)(googlepolicy.LogContext{})
			assert.False(t, exists)
			assert.Nil(t, val)

			pol := mustDropPolicy(t, "empty-ctx-"+tt.name, tt.target, &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}}, false)
			assert.Equal(t, googlepolicy.FilterNoMatch, pol.FilterLog(googlepolicy.LogContext{}))
		})
	}
}

// TestEmptyScopeFieldsReportAbsent covers a scope that exists but carries no
// name, version, or schema URL.
func TestEmptyScopeFieldsReportAbsent(t *testing.T) {
	lr := plog.NewLogRecord()
	scope := plog.NewScopeLogs()
	res := plog.NewResourceLogs()

	fields := []policyv1.ScopeField{
		policyv1.ScopeField_SCOPE_FIELD_NAME,
		policyv1.ScopeField_SCOPE_FIELD_VERSION,
		policyv1.ScopeField_SCOPE_FIELD_SCHEMA_URL,
	}

	for _, field := range fields {
		t.Run(field.String(), func(t *testing.T) {
			target := scopeFieldTarget(field)

			val, exists := mustExtract(t, target)(logContext(lr, scope, res))
			assert.False(t, exists)
			assert.Nil(t, val)

			pol := mustDropPolicy(t, "scope-"+field.String(), target, &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}}, false)
			assert.False(t, matchesLog(pol, lr, scope, res))

			// Value predicates do NOT match unset scope fields.
			equalsPol := mustDropPolicy(t, "scope-empty-"+field.String(), target, equalsString(""), false)
			assert.False(t, matchesLog(equalsPol, lr, scope, res))

			globPol := mustDropPolicy(t, "scope-glob-"+field.String(), target, &policyv1.Predicate{Kind: &policyv1.Predicate_Glob{Glob: "*"}}, false)
			assert.False(t, matchesLog(globPol, lr, scope, res))
		})
	}
}

// TestNestedAttributePaths exercises AttributePath traversal through maps and
// verifies that descending into slices or scalars reports absent.
func TestNestedAttributePaths(t *testing.T) {
	log, scope, res := newTestLogBundle()
	ctx := logContext(log, scope, res)

	tests := []struct {
		name       string
		path       []string
		wantValue  any
		wantExists bool
	}{
		{name: "top-level scalar", path: []string{"http.method"}, wantValue: "GET", wantExists: true},
		{name: "map descent", path: []string{"metadata", "env"}, wantValue: "prod", wantExists: true},
		{name: "slice traversal into scalar element is unsupported", path: []string{"user.roles", "1"}, wantValue: nil, wantExists: false},
		{name: "slice traversal into nested map is unsupported", path: []string{"items", "0", "id"}, wantValue: nil, wantExists: false},
		{name: "slice traversal with non-numeric segment is unsupported", path: []string{"user.roles", "not_an_int"}, wantValue: nil, wantExists: false},
		{name: "whole slice value", path: []string{"user.roles"}, wantValue: []any{"viewer", "admin"}, wantExists: true},
		{name: "missing top-level key", path: []string{"nope"}, wantValue: nil, wantExists: false},
		{name: "missing nested key", path: []string{"metadata", "nope"}, wantValue: nil, wantExists: false},
		{name: "descend into scalar", path: []string{"http.method", "deeper"}, wantValue: nil, wantExists: false},
		{name: "descend into bytes", path: []string{"binary.id", "0"}, wantValue: nil, wantExists: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			val, exists := mustExtract(t, logAttrTarget(tt.path...))(ctx)
			assert.Equal(t, tt.wantExists, exists)
			assert.Equal(t, tt.wantValue, val)
		})
	}

	t.Run("resource attribute path", func(t *testing.T) {
		val, exists := mustExtract(t, resourceAttrTarget("cloud.zone"))(ctx)
		assert.True(t, exists)
		assert.Equal(t, "us-central1-a", val)

		val, exists = mustExtract(t, resourceAttrTarget("cloud.zone", "nested"))(ctx)
		assert.False(t, exists)
		assert.Nil(t, val)
	})

	t.Run("scope attribute path", func(t *testing.T) {
		val, exists := mustExtract(t, scopeAttrTarget("scope.tag"))(ctx)
		assert.True(t, exists)
		assert.Equal(t, "backend", val)

		val, exists = mustExtract(t, scopeAttrTarget("missing"))(ctx)
		assert.False(t, exists)
		assert.Nil(t, val)
	})
}

// TestDriverLoadPolicyErrors covers the failure paths of Driver.LoadPolicy.
// Loading goes through googlepolicy.LoadPolicy, the way the policy manager
// does it, so the "type" routing envelope is stripped by the registry before
// the driver decodes with DiscardUnknown: false.
func TestDriverLoadPolicyErrors(t *testing.T) {
	tests := []struct {
		name    string
		raw     map[string]any
		wantErr error
	}{
		{
			name: "empty id",
			raw: map[string]any{
				"type":   "log_filter",
				"id":     "",
				"action": "ACTION_DROP",
				"matchers": []any{
					map[string]any{
						"target":    map[string]any{"record_field": "LOG_RECORD_FIELD_BODY"},
						"predicate": map[string]any{"existence": map[string]any{}},
					},
				},
			},
			wantErr: googlepolicy.ErrPolicyFailedValidation,
		},
		{
			name: "missing action due to typo'd top-level field",
			raw: map[string]any{
				"type":    "log_filter",
				"id":      "typo-policy",
				"actions": "ACTION_DROP", // unknown field rejected by DiscardUnknown: false -> load error
				"matchers": []any{
					map[string]any{
						"target":    map[string]any{"record_field": "LOG_RECORD_FIELD_BODY"},
						"predicate": map[string]any{"existence": map[string]any{}},
					},
				},
			},
			wantErr: googlepolicy.ErrPolicyFailedToLoad,
		},
		{
			name: "missing target due to typo'd nested field",
			raw: map[string]any{
				"type":   "log_filter",
				"id":     "typo-nested",
				"action": "ACTION_DROP",
				"matchers": []any{
					map[string]any{
						"target": map[string]any{
							"recordfield": "LOG_RECORD_FIELD_BODY", // unknown field rejected by DiscardUnknown: false -> load error
						},
						"predicate": map[string]any{"existence": map[string]any{}},
					},
				},
			},
			wantErr: googlepolicy.ErrPolicyFailedToLoad,
		},
		{
			name: "invalid enum value",
			raw: map[string]any{
				"type":   "log_filter",
				"id":     "bad-enum",
				"action": "ACTION_NOPE",
			},
			wantErr: googlepolicy.ErrPolicyFailedToLoad,
		},
		{
			name: "unrecognized numeric enum value",
			raw: map[string]any{
				"type":   "log_filter",
				"id":     "bad-enum-num",
				"action": 999,
				"matchers": []any{
					map[string]any{
						"target":    map[string]any{"record_field": "LOG_RECORD_FIELD_BODY"},
						"predicate": map[string]any{"existence": map[string]any{}},
					},
				},
			},
			wantErr: googlepolicy.ErrPolicyFailedValidation,
		},
		{
			name: "valid json but invalid policy",
			raw: map[string]any{
				"type":   "log_filter",
				"id":     "no-matchers",
				"action": "ACTION_DROP",
			},
			wantErr: googlepolicy.ErrPolicyFailedValidation,
		},
		{
			// A config value that cannot be JSON-encoded must surface as an
			// error from the marshal step rather than panicking.
			name: "unmarshalable config value",
			raw: map[string]any{
				"type": "log_filter",
				"id":   make(chan int),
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
			"type":             "log_filter",
			"id":               "unknown-top-field-policy",
			"action":           "ACTION_DROP",
			"future_top_field": "unexpected_server_metadata",
			"matchers": []any{
				map[string]any{
					"target":    map[string]any{"record_field": "LOG_RECORD_FIELD_BODY"},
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
			"type":   "log_filter",
			"id":     "unknown-nested-field-policy",
			"action": "ACTION_DROP",
			"matchers": []any{
				map[string]any{
					"target":              map[string]any{"record_field": "LOG_RECORD_FIELD_BODY"},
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
			"unknown-wire-policy",
			recordFieldTarget(policyv1.LogRecordField_LOG_RECORD_FIELD_BODY),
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

// TestDriverRoutesItsProto pins the link between the proto a control plane puts
// on the wire and the policy type this driver is registered under. It is the
// only reason a LogFilterPolicy delivered over xDS reaches this package:
// the wire message carries no policy type of its own, so the registry has to
// recognise it by descriptor.
func TestDriverRoutesItsProto(t *testing.T) {
	protoName := (&policyv1.LogFilterPolicy{}).ProtoReflect().Descriptor().FullName()

	got, ok := googlepolicy.PolicyTypeForProto(protoName)
	require.True(t, ok, "no policy type is registered for %s, so log filter policies cannot be routed", protoName)
	assert.Equal(t, PolicyType, got)
}

func TestFilterLog_DuplicateOTLPKeys(t *testing.T) {
	unmarshalLog := func(t *testing.T, rawJSON string) googlepolicy.LogContext {
		t.Helper()
		var u plog.JSONUnmarshaler
		ld, err := u.UnmarshalLogs([]byte(rawJSON))
		require.NoError(t, err)
		rl := ld.ResourceLogs().At(0)
		sl := rl.ScopeLogs().At(0)
		return logContext(sl.LogRecords().At(0), sl, rl)
	}

	dropAttr, err := NewPolicyFromProto(&policyv1.LogFilterPolicy{
		Id:     "drop-dup-attr",
		Action: policyv1.Action_ACTION_DROP.Enum(),
		Matchers: []*policyv1.LogMatcher{{
			Target: &policyv1.LogFieldSelector{
				Target: &policyv1.LogFieldSelector_LogAttributePath{
					LogAttributePath: &policyv1.AttributePath{Segments: []string{"dup_filter"}},
				},
			},
			Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
				Equality: &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: "drop_val"}},
			}},
		}},
	})
	require.NoError(t, err)

	keepTrusted, err := NewPolicyFromProto(&policyv1.LogFilterPolicy{
		Id:     "keep-trusted",
		Action: policyv1.Action_ACTION_KEEP.Enum(),
		Matchers: []*policyv1.LogMatcher{{
			Target: &policyv1.LogFieldSelector{
				Target: &policyv1.LogFieldSelector_LogAttributePath{
					LogAttributePath: &policyv1.AttributePath{Segments: []string{"dup_keep"}},
				},
			},
			Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
				Equality: &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: "trusted"}},
			}},
		}},
	})
	require.NoError(t, err)

	safeThenDrop := unmarshalLog(t, `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"attributes":[
		{"key":"dup_filter","value":{"stringValue":"safe_val"}},
		{"key":"dup_filter","value":{"stringValue":"drop_val"}},
		{"key":"dup_keep","value":{"stringValue":"trusted"}},
		{"key":"dup_keep","value":{"stringValue":"untrusted"}}
	]}]}]}]}`)
	assert.Equal(t, googlepolicy.FilterDrop, dropAttr.FilterLog(safeThenDrop))
	assert.Equal(t, googlepolicy.FilterNoMatch, keepTrusted.FilterLog(safeThenDrop))

	dropThenSafe := unmarshalLog(t, `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"attributes":[
		{"key":"dup_filter","value":{"stringValue":"drop_val"}},
		{"key":"dup_filter","value":{"stringValue":"safe_val"}},
		{"key":"dup_keep","value":{"stringValue":"untrusted"}},
		{"key":"dup_keep","value":{"stringValue":"trusted"}}
	]}]}]}]}`)
	assert.Equal(t, googlepolicy.FilterNoMatch, dropAttr.FilterLog(dropThenSafe))
	assert.Equal(t, googlepolicy.FilterKeep, keepTrusted.FilterLog(dropThenSafe))
}
