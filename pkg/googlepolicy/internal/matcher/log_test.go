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
	"testing"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
)

func TestCompileLogMatcherAndExtractor(t *testing.T) {
	t.Run("error cases", func(t *testing.T) {
		_, err := CompileLogExtractor(nil)
		assert.ErrorIs(t, err, ErrMissingLogTarget)

		_, err = CompileLogExtractor(&policyv1.LogFieldSelector{})
		assert.ErrorIs(t, err, ErrMissingLogTarget)

		_, err = CompileLogExtractor(&policyv1.LogFieldSelector{
			Target: &policyv1.LogFieldSelector_RecordField{
				RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_UNSPECIFIED,
			},
		})
		assert.ErrorContains(t, err, "log record field cannot be unspecified")

		_, err = CompileLogExtractor(&policyv1.LogFieldSelector{
			Target: &policyv1.LogFieldSelector_ScopeField{
				ScopeField: policyv1.ScopeField_SCOPE_FIELD_UNSPECIFIED,
			},
		})
		assert.ErrorContains(t, err, "scope field cannot be unspecified")

		_, err = CompileLogExtractor(&policyv1.LogFieldSelector{
			Target: &policyv1.LogFieldSelector_LogAttributePath{},
		})
		assert.ErrorContains(t, err, "log attribute path cannot be empty")

		_, err = CompileLogExtractor(&policyv1.LogFieldSelector{
			Target: &policyv1.LogFieldSelector_ResourceAttributePath{},
		})
		assert.ErrorContains(t, err, "resource attribute path cannot be empty")

		_, err = CompileLogExtractor(&policyv1.LogFieldSelector{
			Target: &policyv1.LogFieldSelector_ScopeAttributePath{},
		})
		assert.ErrorContains(t, err, "scope attribute path cannot be empty")

		_, err = CompileLogMatcher(&policyv1.LogMatcher{})
		assert.ErrorIs(t, err, ErrMissingLogTarget)

		_, err = CompileLogMatcher(&policyv1.LogMatcher{
			Target: &policyv1.LogFieldSelector{
				Target: &policyv1.LogFieldSelector_RecordField{
					RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_BODY,
				},
			},
		})
		assert.ErrorIs(t, err, ErrMissingPredicate)
	})

	t.Run("all selectors populated vs empty/zero context", func(t *testing.T) {
		ld := plog.NewLogs()
		rl := ld.ResourceLogs().AppendEmpty()
		rl.Resource().Attributes().PutStr("res.key", "res-val")
		sl := rl.ScopeLogs().AppendEmpty()
		sl.Scope().SetName("my-scope")
		sl.Scope().SetVersion("v1")
		sl.SetSchemaUrl("https://schema.example/v1")
		sl.Scope().Attributes().PutStr("scope.key", "scope-val")

		lr := sl.LogRecords().AppendEmpty()
		lr.Body().SetStr("hello")
		lr.SetSeverityText("INFO")
		lr.SetSeverityNumber(plog.SeverityNumberInfo)
		tid := pcommon.TraceID([16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})
		sid := pcommon.SpanID([8]byte{1, 2, 3, 4, 5, 6, 7, 8})
		lr.SetTraceID(tid)
		lr.SetSpanID(sid)
		lr.Attributes().PutStr("log.key", "log-val")

		fullCtx := googlepolicy.LogContext{
			Record:         lr,
			Resource:       rl.Resource(),
			Scope:          sl.Scope(),
			ScopeSchemaURL: sl.SchemaUrl(),
		}

		emptyRecord := plog.NewLogRecord()
		emptyScope := pcommon.NewInstrumentationScope()
		emptyRes := pcommon.NewResource()
		emptyLoadedCtx := googlepolicy.LogContext{
			Record:   emptyRecord,
			Resource: emptyRes,
			Scope:    emptyScope,
		}

		selectors := []struct {
			name    string
			target  *policyv1.LogFieldSelector
			wantVal any
		}{
			{
				name: "record_field BODY",
				target: &policyv1.LogFieldSelector{
					Target: &policyv1.LogFieldSelector_RecordField{
						RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_BODY,
					},
				},
				wantVal: "hello",
			},
			{
				name: "record_field SEVERITY_TEXT",
				target: &policyv1.LogFieldSelector{
					Target: &policyv1.LogFieldSelector_RecordField{
						RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_SEVERITY_TEXT,
					},
				},
				wantVal: "INFO",
			},
			{
				name: "record_field SEVERITY_NUMBER",
				target: &policyv1.LogFieldSelector{
					Target: &policyv1.LogFieldSelector_RecordField{
						RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_SEVERITY_NUMBER,
					},
				},
				wantVal: int64(plog.SeverityNumberInfo),
			},
			{
				name: "record_field TRACE_ID",
				target: &policyv1.LogFieldSelector{
					Target: &policyv1.LogFieldSelector_RecordField{
						RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_TRACE_ID,
					},
				},
				wantVal: tid,
			},
			{
				name: "record_field SPAN_ID",
				target: &policyv1.LogFieldSelector{
					Target: &policyv1.LogFieldSelector_RecordField{
						RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_SPAN_ID,
					},
				},
				wantVal: sid,
			},
			{
				name: "log_attribute",
				target: &policyv1.LogFieldSelector{
					Target: &policyv1.LogFieldSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"log.key"}},
					},
				},
				wantVal: "log-val",
			},
			{
				name: "resource_attribute",
				target: &policyv1.LogFieldSelector{
					Target: &policyv1.LogFieldSelector_ResourceAttributePath{
						ResourceAttributePath: &policyv1.AttributePath{Segments: []string{"res.key"}},
					},
				},
				wantVal: "res-val",
			},
			{
				name: "scope_attribute",
				target: &policyv1.LogFieldSelector{
					Target: &policyv1.LogFieldSelector_ScopeAttributePath{
						ScopeAttributePath: &policyv1.AttributePath{Segments: []string{"scope.key"}},
					},
				},
				wantVal: "scope-val",
			},
			{
				name: "scope_field NAME",
				target: &policyv1.LogFieldSelector{
					Target: &policyv1.LogFieldSelector_ScopeField{
						ScopeField: policyv1.ScopeField_SCOPE_FIELD_NAME,
					},
				},
				wantVal: "my-scope",
			},
			{
				name: "scope_field VERSION",
				target: &policyv1.LogFieldSelector{
					Target: &policyv1.LogFieldSelector_ScopeField{
						ScopeField: policyv1.ScopeField_SCOPE_FIELD_VERSION,
					},
				},
				wantVal: "v1",
			},
			{
				name: "scope_field SCHEMA_URL",
				target: &policyv1.LogFieldSelector{
					Target: &policyv1.LogFieldSelector_ScopeField{
						ScopeField: policyv1.ScopeField_SCOPE_FIELD_SCHEMA_URL,
					},
				},
				wantVal: "https://schema.example/v1",
			},
		}

		for _, tc := range selectors {
			t.Run(tc.name, func(t *testing.T) {
				cm, err := CompileLogMatcher(&policyv1.LogMatcher{
					Target:    tc.target,
					Predicate: predExists(),
				})
				require.NoError(t, err)

				assert.True(t, cm.Eval(fullCtx))
				assert.False(t, cm.Eval(googlepolicy.LogContext{}))
				assert.False(t, cm.Eval(emptyLoadedCtx))

				ext, err := CompileLogExtractor(tc.target)
				require.NoError(t, err)
				val, ok := ext(fullCtx)
				assert.True(t, ok)
				assert.Equal(t, tc.wantVal, val)
			})
		}

		// Also verify non-string body (e.g. int) and empty-string body on BODY extractor.
		bodyExt, err := CompileLogExtractor(&policyv1.LogFieldSelector{
			Target: &policyv1.LogFieldSelector_RecordField{
				RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_BODY,
			},
		})
		require.NoError(t, err)

		lrEmptyStr := plog.NewLogRecord()
		lrEmptyStr.Body().SetStr("")
		val, ok := bodyExt(googlepolicy.LogContext{Record: lrEmptyStr})
		assert.False(t, ok)
		assert.Nil(t, val)

		lrInt := plog.NewLogRecord()
		lrInt.Body().SetInt(123)
		val, ok = bodyExt(googlepolicy.LogContext{Record: lrInt})
		assert.True(t, ok)
		assert.Equal(t, int64(123), val)

		lrMap := plog.NewLogRecord()
		lrMap.Body().SetEmptyMap().PutStr("env", "prod")
		val, ok = bodyExt(googlepolicy.LogContext{Record: lrMap})
		assert.True(t, ok)
		assert.Equal(t, ValueToAny(lrMap.Body()), val)

		// Empty trace_id and span_id on a non-zero LogRecord return ("", false),
		// so existence is false while string predicates match "".
		for _, field := range []policyv1.LogRecordField{
			policyv1.LogRecordField_LOG_RECORD_FIELD_TRACE_ID,
			policyv1.LogRecordField_LOG_RECORD_FIELD_SPAN_ID,
		} {
			target := &policyv1.LogFieldSelector{
				Target: &policyv1.LogFieldSelector_RecordField{RecordField: field},
			}
			ext, err := CompileLogExtractor(target)
			require.NoError(t, err)

			val, ok := ext(emptyLoadedCtx)
			assert.False(t, ok)
			assert.Equal(t, "", val)

			zeroVal, zeroOK := ext(googlepolicy.LogContext{})
			assert.False(t, zeroOK)
			assert.Nil(t, zeroVal)

			eqEmpty, err := CompileLogMatcher(&policyv1.LogMatcher{
				Target:    target,
				Predicate: predEquals(strValue("")),
			})
			require.NoError(t, err)
			assert.True(t, eqEmpty.Eval(emptyLoadedCtx))
			assert.False(t, eqEmpty.Eval(googlepolicy.LogContext{}))
		}
	})
}

func BenchmarkLogBodyExtractor(b *testing.B) {
	bodyExt, err := CompileLogExtractor(&policyv1.LogFieldSelector{
		Target: &policyv1.LogFieldSelector_RecordField{
			RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_BODY,
		},
	})
	require.NoError(b, err)

	makeCtx := func(set func(pcommon.Value)) googlepolicy.LogContext {
		lr := plog.NewLogRecord()
		set(lr.Body())
		return googlepolicy.LogContext{Record: lr}
	}

	cases := []struct {
		name string
		ctx  googlepolicy.LogContext
	}{
		{name: "string", ctx: makeCtx(func(v pcommon.Value) { v.SetStr("hello world") })},
		{name: "empty_string", ctx: makeCtx(func(v pcommon.Value) { v.SetStr("") })},
		{name: "empty", ctx: makeCtx(func(pcommon.Value) {})},
		{name: "map", ctx: makeCtx(func(v pcommon.Value) { v.SetEmptyMap().PutStr("env", "prod") })},
		{name: "int", ctx: makeCtx(func(v pcommon.Value) { v.SetInt(1000) })},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_, _ = bodyExt(tc.ctx)
			}
		})
	}
}
