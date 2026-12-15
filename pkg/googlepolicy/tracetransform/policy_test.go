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

package tracetransform

import (
	"math"
	"testing"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

func newTestTraceBundle() (ptrace.Span, ptrace.ScopeSpans, ptrace.ResourceSpans) {
	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	rs.Resource().Attributes().PutStr("cloud.zone", "us-central1-a")
	rs.Resource().Attributes().PutStr("service.name", "checkout-api")

	ss := rs.ScopeSpans().AppendEmpty()
	ss.Scope().SetName("my.tracer")
	ss.Scope().SetVersion("v1.2.3")
	ss.SetSchemaUrl("https://opentelemetry.io/schemas/1.24.0")
	ss.Scope().Attributes().PutStr("scope.tag", "backend")

	span := ss.Spans().AppendEmpty()
	span.SetName("GET /users/12345")
	span.SetKind(ptrace.SpanKindServer)
	span.SetTraceID(pcommon.TraceID([16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}))
	span.SetSpanID(pcommon.SpanID([8]byte{1, 2, 3, 4, 5, 6, 7, 8}))
	span.SetParentSpanID(pcommon.SpanID([8]byte{9, 10, 11, 12, 13, 14, 15, 16}))
	span.Attributes().PutStr("http.method", "GET")
	span.Attributes().PutStr("http.url", "https://example.com/checkout?token=secret123&user=42")
	span.Attributes().PutInt("http.status_code", 200)
	span.Attributes().PutDouble("latency_seconds", 1.25)
	span.Attributes().PutBool("feature.enabled", true)
	span.Attributes().PutEmptyBytes("binary.id").FromRaw([]byte{0x01, 0x02, 0x03})

	meta := span.Attributes().PutEmptyMap("metadata")
	meta.PutStr("env", "prod")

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

func resourceAttrTarget(path ...string) *policyv1.TraceFieldSelector {
	return &policyv1.TraceFieldSelector{
		Target: &policyv1.TraceFieldSelector_ResourceAttributePath{
			ResourceAttributePath: &policyv1.AttributePath{Segments: path},
		},
	}
}

func scopeAttrTarget(path ...string) *policyv1.TraceFieldSelector {
	return &policyv1.TraceFieldSelector{
		Target: &policyv1.TraceFieldSelector_ScopeAttributePath{
			ScopeAttributePath: &policyv1.AttributePath{Segments: path},
		},
	}
}

func strVal(s string) *policyv1.Value {
	return &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: s}}
}

func intVal(n int64) *policyv1.Value {
	return &policyv1.Value{Kind: &policyv1.Value_IntValue{IntValue: n}}
}

func doubleVal(d float64) *policyv1.Value {
	return &policyv1.Value{Kind: &policyv1.Value_DoubleValue{DoubleValue: d}}
}

func boolVal(b bool) *policyv1.Value {
	return &policyv1.Value{Kind: &policyv1.Value_BoolValue{BoolValue: b}}
}

func bytesVal(b []byte) *policyv1.Value {
	return &policyv1.Value{Kind: &policyv1.Value_BytesValue{BytesValue: b}}
}

func spanNameExistsMatcher() *policyv1.TraceMatcher {
	return &policyv1.TraceMatcher{
		Target:    recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME),
		Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{Existence: &emptypb.Empty{}}},
	}
}

func traceTargetAttr(path ...string) *policyv1.TraceTargetSelector {
	return &policyv1.TraceTargetSelector{
		Target: &policyv1.TraceTargetSelector_SpanAttributePath{
			SpanAttributePath: &policyv1.AttributePath{Segments: path},
		},
	}
}

func traceTargetRecordField(field policyv1.SpanRecordField) *policyv1.TraceTargetSelector {
	return &policyv1.TraceTargetSelector{
		Target: &policyv1.TraceTargetSelector_RecordField{
			RecordField: field,
		},
	}
}

func traceAttrSelector(path ...string) *policyv1.TraceAttributeSelector {
	return &policyv1.TraceAttributeSelector{
		Target: &policyv1.TraceAttributeSelector_SpanAttributePath{
			SpanAttributePath: &policyv1.AttributePath{Segments: path},
		},
	}
}

func addOps(target *policyv1.TraceTargetSelector, val *policyv1.Value, upsert bool) []*policyv1.TraceAddition {
	op := &policyv1.TraceAddition{
		Target:        target,
		UpsertEnabled: proto.Bool(upsert),
	}
	if val != nil {
		op.Source = &policyv1.TraceAddition_Value{Value: val}
	}
	return []*policyv1.TraceAddition{op}
}

func removeOps(target *policyv1.TraceAttributeSelector) []*policyv1.TraceRemoval {
	return []*policyv1.TraceRemoval{{Target: target}}
}

func renameOps(source, target *policyv1.TraceAttributeSelector, upsert bool) []*policyv1.TraceRenaming {
	return []*policyv1.TraceRenaming{
		{
			Source:        source,
			Target:        target,
			UpsertEnabled: proto.Bool(upsert),
		},
	}
}

func redactOps(target *policyv1.TraceTargetSelector, regex, replacement string) []*policyv1.TraceRedaction {
	op := &policyv1.TraceRedaction{Target: target}
	if regex != "" {
		op.Pattern = &policyv1.TraceRedaction_Regex{Regex: regex}
	}
	if replacement != "" {
		op.Mask = &policyv1.TraceRedaction_Replacement{Replacement: replacement}
	}
	return []*policyv1.TraceRedaction{op}
}

func unknownFieldBytes() []byte {
	var raw []byte
	raw = protowire.AppendTag(raw, 99, protowire.VarintType)
	raw = protowire.AppendVarint(raw, 1)
	return raw
}

func TestPolicyValidationErrors(t *testing.T) {
	validMatcher := spanNameExistsMatcher()
	validAdd := addOps(traceTargetAttr("tier"), strVal("critical"), false)

	policyWithUnknown := &policyv1.TraceTransformPolicy{
		Id:        "p-unknown",
		Additions: validAdd,
	}
	policyWithUnknown.ProtoReflect().SetUnknown(unknownFieldBytes())

	addWithUnknown := &policyv1.TraceAddition{
		Target: traceTargetAttr("tier"),
		Source: &policyv1.TraceAddition_Value{Value: strVal("v")},
	}
	addWithUnknown.ProtoReflect().SetUnknown(unknownFieldBytes())

	targetWithUnknown := traceTargetAttr("tier")
	targetWithUnknown.ProtoReflect().SetUnknown(unknownFieldBytes())

	valWithUnknown := strVal("v")
	valWithUnknown.ProtoReflect().SetUnknown(unknownFieldBytes())

	pathWithUnknown := &policyv1.AttributePath{Segments: []string{"tier"}}
	pathWithUnknown.ProtoReflect().SetUnknown(unknownFieldBytes())

	attrSelWithUnknown := traceAttrSelector("tier")
	attrSelWithUnknown.ProtoReflect().SetUnknown(unknownFieldBytes())

	removeWithUnknown := &policyv1.TraceRemoval{Target: traceAttrSelector("tier")}
	removeWithUnknown.ProtoReflect().SetUnknown(unknownFieldBytes())

	renameWithUnknown := &policyv1.TraceRenaming{Source: traceAttrSelector("a"), Target: traceAttrSelector("b")}
	renameWithUnknown.ProtoReflect().SetUnknown(unknownFieldBytes())

	redactWithUnknown := &policyv1.TraceRedaction{Target: traceTargetAttr("tier")}
	redactWithUnknown.ProtoReflect().SetUnknown(unknownFieldBytes())

	matcherWithUnknown := spanNameExistsMatcher()
	matcherWithUnknown.ProtoReflect().SetUnknown(unknownFieldBytes())

	matcherTargetWithUnknown := recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME)
	matcherTargetWithUnknown.ProtoReflect().SetUnknown(unknownFieldBytes())

	matcherPathWithUnknown := &policyv1.AttributePath{Segments: []string{"http.method"}}
	matcherPathWithUnknown.ProtoReflect().SetUnknown(unknownFieldBytes())

	matcherPredWithUnknown := &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{Existence: &emptypb.Empty{}}}
	matcherPredWithUnknown.ProtoReflect().SetUnknown(unknownFieldBytes())

	matcherEqValWithUnknown := strVal("GET")
	matcherEqValWithUnknown.ProtoReflect().SetUnknown(unknownFieldBytes())

	tests := []struct {
		name      string
		proto     *policyv1.TraceTransformPolicy
		errExpect error
		errSubstr string
	}{
		{
			name:      "nil proto",
			proto:     nil,
			errExpect: ErrNilProto,
		},
		{
			name: "missing id",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "",
				Matchers:  []*policyv1.TraceMatcher{validMatcher},
				Additions: validAdd,
			},
			errExpect: ErrMissingID,
		},
		{
			name: "missing operations (all four stage lists empty)",
			proto: &policyv1.TraceTransformPolicy{
				Id:       "p-no-ops",
				Matchers: []*policyv1.TraceMatcher{validMatcher},
			},
			errExpect: ErrMissingAction,
		},
		{
			name:      "unknown wire field on policy",
			proto:     policyWithUnknown,
			errExpect: ErrUnsupportedAction,
		},
		{
			name: "unknown wire field on addition",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-add-unknown",
				Additions: []*policyv1.TraceAddition{addWithUnknown},
			},
			errExpect: ErrUnsupportedAction,
		},
		{
			name: "unknown wire field on addition target",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-add-target-unknown",
				Additions: addOps(targetWithUnknown, strVal("v"), false),
			},
			errExpect: ErrUnsupportedAction,
		},
		{
			name: "unknown wire field on addition value",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-add-val-unknown",
				Additions: addOps(traceTargetAttr("tier"), valWithUnknown, false),
			},
			errExpect: ErrUnsupportedAction,
		},
		{
			name: "unknown wire field on addition attribute path",
			proto: &policyv1.TraceTransformPolicy{
				Id: "p-add-path-unknown",
				Additions: addOps(&policyv1.TraceTargetSelector{
					Target: &policyv1.TraceTargetSelector_SpanAttributePath{SpanAttributePath: pathWithUnknown},
				}, strVal("v"), false),
			},
			errExpect: ErrUnsupportedAction,
		},
		{
			name: "unknown wire field on removal",
			proto: &policyv1.TraceTransformPolicy{
				Id:       "p-rem-unknown",
				Removals: []*policyv1.TraceRemoval{removeWithUnknown},
			},
			errExpect: ErrUnsupportedAction,
		},
		{
			name: "unknown wire field on removal selector",
			proto: &policyv1.TraceTransformPolicy{
				Id:       "p-rem-sel-unknown",
				Removals: removeOps(attrSelWithUnknown),
			},
			errExpect: ErrUnsupportedAction,
		},
		{
			name: "unknown wire field on renaming",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-ren-unknown",
				Renamings: []*policyv1.TraceRenaming{renameWithUnknown},
			},
			errExpect: ErrUnsupportedAction,
		},
		{
			name: "unknown wire field on renaming source selector",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-ren-src-unknown",
				Renamings: renameOps(attrSelWithUnknown, traceAttrSelector("b"), false),
			},
			errExpect: ErrUnsupportedAction,
		},
		{
			name: "unknown wire field on renaming target selector",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-ren-tgt-unknown",
				Renamings: renameOps(traceAttrSelector("a"), attrSelWithUnknown, false),
			},
			errExpect: ErrUnsupportedAction,
		},
		{
			name: "unknown wire field on redaction",
			proto: &policyv1.TraceTransformPolicy{
				Id:         "p-red-unknown",
				Redactions: []*policyv1.TraceRedaction{redactWithUnknown},
			},
			errExpect: ErrUnsupportedAction,
		},
		{
			name: "unknown wire field on redaction target",
			proto: &policyv1.TraceTransformPolicy{
				Id:         "p-red-target-unknown",
				Redactions: redactOps(targetWithUnknown, "", ""),
			},
			errExpect: ErrUnsupportedAction,
		},
		{
			name: "unknown wire field on matcher",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-matcher-unknown",
				Matchers:  []*policyv1.TraceMatcher{matcherWithUnknown},
				Additions: validAdd,
			},
			errExpect: ErrUnsupportedAction,
		},
		{
			name: "unknown wire field on matcher target",
			proto: &policyv1.TraceTransformPolicy{
				Id: "p-matcher-target-unknown",
				Matchers: []*policyv1.TraceMatcher{
					{
						Target:    matcherTargetWithUnknown,
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{Existence: &emptypb.Empty{}}},
					},
				},
				Additions: validAdd,
			},
			errExpect: ErrUnsupportedAction,
		},
		{
			name: "unknown wire field on matcher target attribute path",
			proto: &policyv1.TraceTransformPolicy{
				Id: "p-matcher-path-unknown",
				Matchers: []*policyv1.TraceMatcher{
					{
						Target: &policyv1.TraceFieldSelector{
							Target: &policyv1.TraceFieldSelector_SpanAttributePath{SpanAttributePath: matcherPathWithUnknown},
						},
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{Existence: &emptypb.Empty{}}},
					},
				},
				Additions: validAdd,
			},
			errExpect: ErrUnsupportedAction,
		},
		{
			name: "unknown wire field on matcher predicate",
			proto: &policyv1.TraceTransformPolicy{
				Id: "p-matcher-pred-unknown",
				Matchers: []*policyv1.TraceMatcher{
					{
						Target:    recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME),
						Predicate: matcherPredWithUnknown,
					},
				},
				Additions: validAdd,
			},
			errExpect: ErrUnsupportedAction,
		},
		{
			name: "unknown wire field on matcher predicate equality value",
			proto: &policyv1.TraceTransformPolicy{
				Id: "p-matcher-eq-val-unknown",
				Matchers: []*policyv1.TraceMatcher{
					{
						Target:    spanAttrTarget("http.method"),
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{Equality: matcherEqValWithUnknown}},
					},
				},
				Additions: validAdd,
			},
			errExpect: ErrUnsupportedAction,
		},
		{
			name: "nil addition element",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-nil-add",
				Additions: []*policyv1.TraceAddition{nil},
			},
			errExpect: ErrMissingAction,
		},
		{
			name: "nil removal element",
			proto: &policyv1.TraceTransformPolicy{
				Id:       "p-nil-rem",
				Removals: []*policyv1.TraceRemoval{nil},
			},
			errExpect: ErrMissingTarget,
		},
		{
			name: "nil renaming element",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-nil-ren",
				Renamings: []*policyv1.TraceRenaming{nil},
			},
			errExpect: ErrMissingAction,
		},
		{
			name: "nil redaction element",
			proto: &policyv1.TraceTransformPolicy{
				Id:         "p-nil-red",
				Redactions: []*policyv1.TraceRedaction{nil},
			},
			errExpect: ErrMissingAction,
		},
		{
			name: "invalid matcher",
			proto: &policyv1.TraceTransformPolicy{
				Id: "p-bad-matcher",
				Matchers: []*policyv1.TraceMatcher{
					{
						Target:    nil,
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{Existence: &emptypb.Empty{}}},
					},
				},
				Additions: validAdd,
			},
			errSubstr: "matcher[0]:",
		},
		{
			name: "add missing target (nil selector)",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-nil-target",
				Additions: addOps(nil, strVal("val"), false),
			},
			errExpect: ErrMissingTarget,
		},
		{
			name: "add missing target (empty oneof)",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-empty-target-oneof",
				Additions: addOps(&policyv1.TraceTargetSelector{}, strVal("val"), false),
			},
			errExpect: ErrMissingTarget,
		},
		{
			name: "add typed-nil span_attribute_path oneof",
			proto: &policyv1.TraceTransformPolicy{
				Id: "p-typed-nil-attr",
				Additions: addOps(&policyv1.TraceTargetSelector{
					Target: (*policyv1.TraceTargetSelector_SpanAttributePath)(nil),
				}, strVal("val"), false),
			},
			errExpect: ErrMissingTarget,
		},
		{
			name: "add empty span_attribute_path",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-empty-span-attr",
				Additions: addOps(traceTargetAttr(), strVal("val"), false),
			},
			errSubstr: "span attribute path cannot be empty",
		},
		{
			name: "add empty segment in span_attribute_path",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-empty-seg",
				Additions: addOps(traceTargetAttr("http", ""), strVal("val"), false),
			},
			errSubstr: "span attribute path segment[1] cannot be empty",
		},
		{
			name: "add missing value",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-no-val",
				Additions: addOps(traceTargetAttr("k"), nil, false),
			},
			errExpect: ErrMissingValue,
		},
		{
			name: "add typed-nil source oneof",
			proto: &policyv1.TraceTransformPolicy{
				Id: "p-typed-nil-src",
				Additions: []*policyv1.TraceAddition{
					{
						Target: traceTargetAttr("k"),
						Source: (*policyv1.TraceAddition_Value)(nil),
					},
				},
			},
			errExpect: ErrMissingValue,
		},
		{
			name: "add empty Value kind",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-empty-val-kind",
				Additions: addOps(traceTargetAttr("k"), &policyv1.Value{}, false),
			},
			errExpect: ErrMissingValue,
		},
		{
			name: "add NaN double value",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-nan-val",
				Additions: addOps(traceTargetAttr("k"), doubleVal(math.NaN()), false),
			},
			errSubstr: "double_value must be finite",
		},
		{
			name: "add +Inf double value",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-inf-val",
				Additions: addOps(traceTargetAttr("k"), doubleVal(math.Inf(1)), false),
			},
			errSubstr: "double_value must be finite",
		},
		{
			name: "add unspecified record_field",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-unspec-record-field",
				Additions: addOps(traceTargetRecordField(policyv1.SpanRecordField_SPAN_RECORD_FIELD_UNSPECIFIED), strVal("val"), false),
			},
			errSubstr: "span record field cannot be unspecified",
		},
		{
			name: "add unrecognized record_field",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-unknown-record-field",
				Additions: addOps(traceTargetRecordField(policyv1.SpanRecordField(99)), strVal("val"), false),
			},
			errExpect: ErrUnsupportedAction,
		},
		{
			name: "add NAME non-string value",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-name-int",
				Additions: addOps(traceTargetRecordField(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME), intVal(42), false),
			},
			errSubstr: "span record field NAME requires a string value",
		},
		{
			name: "add immutable TRACE_ID",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-add-trace-id",
				Additions: addOps(traceTargetRecordField(policyv1.SpanRecordField_SPAN_RECORD_FIELD_TRACE_ID), strVal("0102030405060708090a0b0c0d0e0f10"), true),
			},
			errExpect: ErrImmutableField,
		},
		{
			name: "add immutable SPAN_ID",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-add-span-id",
				Additions: addOps(traceTargetRecordField(policyv1.SpanRecordField_SPAN_RECORD_FIELD_SPAN_ID), strVal("0102030405060708"), true),
			},
			errExpect: ErrImmutableField,
		},
		{
			name: "add immutable PARENT_SPAN_ID",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-add-parent-span-id",
				Additions: addOps(traceTargetRecordField(policyv1.SpanRecordField_SPAN_RECORD_FIELD_PARENT_SPAN_ID), strVal("0102030405060708"), true),
			},
			errExpect: ErrImmutableField,
		},
		{
			name: "add immutable KIND",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-add-kind",
				Additions: addOps(traceTargetRecordField(policyv1.SpanRecordField_SPAN_RECORD_FIELD_KIND), strVal("SERVER"), true),
			},
			errExpect: ErrImmutableField,
		},
		{
			name: "remove missing target",
			proto: &policyv1.TraceTransformPolicy{
				Id:       "p-rem-nil",
				Removals: removeOps(nil),
			},
			errExpect: ErrMissingTarget,
		},
		{
			name: "remove empty target oneof",
			proto: &policyv1.TraceTransformPolicy{
				Id:       "p-rem-empty-oneof",
				Removals: removeOps(&policyv1.TraceAttributeSelector{}),
			},
			errExpect: ErrMissingTarget,
		},
		{
			name: "remove empty span attribute path",
			proto: &policyv1.TraceTransformPolicy{
				Id:       "p-rem-empty-path",
				Removals: removeOps(traceAttrSelector()),
			},
			errSubstr: "span attribute path cannot be empty",
		},
		{
			name: "rename missing source",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-ren-no-src",
				Renamings: renameOps(nil, traceAttrSelector("b"), false),
			},
			errExpect: ErrMissingSource,
		},
		{
			name: "rename empty source oneof",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-ren-empty-src",
				Renamings: renameOps(&policyv1.TraceAttributeSelector{}, traceAttrSelector("b"), false),
			},
			errExpect: ErrMissingSource,
		},
		{
			name: "rename missing target",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-ren-no-tgt",
				Renamings: renameOps(traceAttrSelector("a"), nil, false),
			},
			errExpect: ErrMissingTarget,
		},
		{
			name: "rename empty target oneof",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-ren-empty-tgt",
				Renamings: renameOps(traceAttrSelector("a"), &policyv1.TraceAttributeSelector{}, false),
			},
			errExpect: ErrMissingTarget,
		},
		{
			name: "rename source is ancestor of target",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-ren-src-prefix",
				Renamings: renameOps(traceAttrSelector("a"), traceAttrSelector("a", "b"), true),
			},
			errSubstr: "rename source cannot be an ancestor of target",
		},
		{
			name: "rename target is ancestor of source",
			proto: &policyv1.TraceTransformPolicy{
				Id:        "p-ren-tgt-prefix",
				Renamings: renameOps(traceAttrSelector("a", "b"), traceAttrSelector("a"), true),
			},
			errSubstr: "rename target cannot be an ancestor of source",
		},
		{
			name: "redact missing target",
			proto: &policyv1.TraceTransformPolicy{
				Id:         "p-red-nil-target",
				Redactions: redactOps(nil, "", ""),
			},
			errExpect: ErrMissingTarget,
		},
		{
			name: "redact empty target oneof",
			proto: &policyv1.TraceTransformPolicy{
				Id:         "p-red-empty-oneof",
				Redactions: redactOps(&policyv1.TraceTargetSelector{}, "", ""),
			},
			errExpect: ErrMissingTarget,
		},
		{
			name: "redact explicit empty regex rejected",
			proto: &policyv1.TraceTransformPolicy{
				Id: "p-red-empty-regex",
				Redactions: []*policyv1.TraceRedaction{
					{
						Target:  traceTargetAttr("http.url"),
						Pattern: &policyv1.TraceRedaction_Regex{Regex: ""},
					},
				},
			},
			errExpect: ErrEmptyRedactRegex,
		},
		{
			name: "redact typed-nil regex rejected",
			proto: &policyv1.TraceTransformPolicy{
				Id: "p-red-typed-nil-regex",
				Redactions: []*policyv1.TraceRedaction{
					{
						Target:  traceTargetAttr("http.url"),
						Pattern: (*policyv1.TraceRedaction_Regex)(nil),
					},
				},
			},
			errExpect: ErrEmptyRedactRegex,
		},
		{
			name: "redact invalid regex syntax",
			proto: &policyv1.TraceTransformPolicy{
				Id:         "p-red-bad-regex",
				Redactions: redactOps(traceTargetAttr("http.url"), "[unclosed", "[REDACTED]"),
			},
			errSubstr: "invalid redact regex",
		},
		{
			name: "redact unspecified record_field",
			proto: &policyv1.TraceTransformPolicy{
				Id:         "p-red-unspec-field",
				Redactions: redactOps(traceTargetRecordField(policyv1.SpanRecordField_SPAN_RECORD_FIELD_UNSPECIFIED), "", ""),
			},
			errSubstr: "span record field cannot be unspecified",
		},
		{
			name: "redact unrecognized record_field",
			proto: &policyv1.TraceTransformPolicy{
				Id:         "p-red-unknown-field",
				Redactions: redactOps(traceTargetRecordField(policyv1.SpanRecordField(99)), "", ""),
			},
			errExpect: ErrUnsupportedAction,
		},
		{
			name: "redact immutable TRACE_ID",
			proto: &policyv1.TraceTransformPolicy{
				Id:         "p-red-trace-id",
				Redactions: redactOps(traceTargetRecordField(policyv1.SpanRecordField_SPAN_RECORD_FIELD_TRACE_ID), "", ""),
			},
			errExpect: ErrImmutableField,
		},
		{
			name: "redact immutable SPAN_ID",
			proto: &policyv1.TraceTransformPolicy{
				Id:         "p-red-span-id",
				Redactions: redactOps(traceTargetRecordField(policyv1.SpanRecordField_SPAN_RECORD_FIELD_SPAN_ID), "", ""),
			},
			errExpect: ErrImmutableField,
		},
		{
			name: "redact immutable PARENT_SPAN_ID",
			proto: &policyv1.TraceTransformPolicy{
				Id:         "p-red-parent-span-id",
				Redactions: redactOps(traceTargetRecordField(policyv1.SpanRecordField_SPAN_RECORD_FIELD_PARENT_SPAN_ID), "", ""),
			},
			errExpect: ErrImmutableField,
		},
		{
			name: "redact immutable KIND",
			proto: &policyv1.TraceTransformPolicy{
				Id:         "p-red-kind",
				Redactions: redactOps(traceTargetRecordField(policyv1.SpanRecordField_SPAN_RECORD_FIELD_KIND), "", ""),
			},
			errExpect: ErrImmutableField,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, err := NewPolicyFromProto(tc.proto)
			require.Error(t, err)
			assert.Nil(t, p)
			if tc.errExpect != nil {
				assert.ErrorIs(t, err, tc.errExpect)
			}
			if tc.errSubstr != "" {
				assert.ErrorContains(t, err, tc.errSubstr)
			}
		})
	}
}

func TestPolicyMetadataAndValidate(t *testing.T) {
	pb := &policyv1.TraceTransformPolicy{
		Id:        "metadata-test",
		Additions: addOps(traceTargetAttr("env"), strVal("prod"), false),
	}
	p, err := NewPolicyFromProto(pb)
	require.NoError(t, err)

	assert.Equal(t, "metadata-test", p.PolicyName())
	assert.Equal(t, PolicyType, p.PolicyType())
	assert.Equal(t, googlepolicy.PolicyClassTransformation, p.PolicyClass())
	assert.Equal(t, []googlepolicy.Signal{googlepolicy.SignalTraces}, p.TargetSignals())
	assert.Equal(t, pb, p.Proto())
	assert.NoError(t, p.Validate())

	// Zero-value and uncompiled Policy instances fail Validate().
	assert.ErrorIs(t, (&Policy{}).Validate(), ErrNilProto)
	assert.ErrorIs(t, (&Policy{proto: &policyv1.TraceTransformPolicy{Id: "empty"}}).Validate(), ErrMissingAction)
}

func TestDriverRegistration_JSONAndProto(t *testing.T) {
	protoName := (&policyv1.TraceTransformPolicy{}).ProtoReflect().Descriptor().FullName()
	gotType, ok := googlepolicy.PolicyTypeForProto(protoName)
	require.True(t, ok, "TraceTransformPolicy proto must be registered in googlepolicy")
	assert.Equal(t, PolicyType, gotType)

	// Load via proto path (xDS).
	pb := &policyv1.TraceTransformPolicy{
		Id: "xds-trace-transform",
		Matchers: []*policyv1.TraceMatcher{
			{
				Target:    recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_KIND),
				Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{Equality: strVal("SERVER")}},
			},
		},
		Additions: addOps(traceTargetAttr("tier"), strVal("gold"), true),
	}
	polFromProto, err := googlepolicy.LoadPolicyFromProto(pb)
	require.NoError(t, err)
	evalProto, ok := polFromProto.(googlepolicy.TraceTransformPolicyEvaluator)
	require.True(t, ok)

	// Load via raw map (file/config path).
	raw := map[string]any{
		"type": "trace_transform",
		"id":   "json-trace-transform",
		"matchers": []any{
			map[string]any{
				"target":    map[string]any{"record_field": "SPAN_RECORD_FIELD_KIND"},
				"predicate": map[string]any{"equality": map[string]any{"string_value": "SERVER"}},
			},
		},
		"additions": []any{
			map[string]any{
				"target":         map[string]any{"span_attribute_path": map[string]any{"segments": []any{"tier"}}},
				"value":          map[string]any{"string_value": "gold"},
				"upsert_enabled": true,
			},
		},
	}
	polFromMap, err := googlepolicy.LoadPolicy(PolicyType, raw)
	require.NoError(t, err)
	evalMap, ok := polFromMap.(googlepolicy.TraceTransformPolicyEvaluator)
	require.True(t, ok)

	span1, ss1, rs1 := newTestTraceBundle()
	assert.Equal(t, googlepolicy.TransformModified, evalProto.TransformTrace(traceContext(span1, ss1, rs1)))
	v1, ok := span1.Attributes().Get("tier")
	require.True(t, ok)
	assert.Equal(t, "gold", v1.Str())

	span2, ss2, rs2 := newTestTraceBundle()
	assert.Equal(t, googlepolicy.TransformModified, evalMap.TransformTrace(traceContext(span2, ss2, rs2)))
	v2, ok := span2.Attributes().Get("tier")
	require.True(t, ok)
	assert.Equal(t, "gold", v2.Str())

	// Unknown JSON fields are rejected atomically (DiscardUnknown: false).
	badRaw := map[string]any{
		"type":          "trace_transform",
		"id":            "bad-json-unknown",
		"unknown_field": true,
		"additions": []any{
			map[string]any{
				"target": map[string]any{"span_attribute_path": map[string]any{"segments": []any{"tier"}}},
				"value":  map[string]any{"string_value": "gold"},
			},
		},
	}
	_, err = googlepolicy.LoadPolicy(PolicyType, badRaw)
	require.Error(t, err)
	assert.ErrorIs(t, err, googlepolicy.ErrPolicyFailedToLoad)

	// Unknown wire fields on proto rejected via driver with ErrPolicyFailedValidation + ErrPolicyUnknownFields.
	badProto := proto.Clone(pb).(*policyv1.TraceTransformPolicy)
	badProto.Matchers[0].ProtoReflect().SetUnknown(unknownFieldBytes())
	_, err = googlepolicy.LoadPolicyFromProto(badProto)
	require.Error(t, err)
	assert.ErrorIs(t, err, googlepolicy.ErrPolicyFailedValidation)
	assert.ErrorIs(t, err, googlepolicy.ErrPolicyUnknownFields)

	// MakePolicySetFromProtos records PolicyClassTransformation on FailedPolicy.
	ps, err := googlepolicy.MakePolicySetFromProtos("test-ps", "rev1", []proto.Message{
		&policyv1.TraceTransformPolicy{Id: "invalid-empty-trace-transform"},
	})
	require.Error(t, err)
	require.NotNil(t, ps)
	require.Len(t, ps.FailedPolicies, 1)
	assert.Equal(t, "invalid-empty-trace-transform", ps.FailedPolicies[0].ID)
	assert.Equal(t, googlepolicy.PolicyClassTransformation, ps.FailedPolicies[0].Class)
}

func TestZeroContextNoPanic(t *testing.T) {
	p, err := NewPolicyFromProto(&policyv1.TraceTransformPolicy{
		Id: "zero-ctx",
		Renamings: []*policyv1.TraceRenaming{
			{Source: traceAttrSelector("a"), Target: traceAttrSelector("b"), UpsertEnabled: proto.Bool(true)},
		},
		Additions: []*policyv1.TraceAddition{
			{Target: traceTargetAttr("c"), Source: &policyv1.TraceAddition_Value{Value: strVal("v")}, UpsertEnabled: proto.Bool(true)},
			{Target: traceTargetRecordField(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME), Source: &policyv1.TraceAddition_Value{Value: strVal("n")}, UpsertEnabled: proto.Bool(true)},
		},
		Removals: []*policyv1.TraceRemoval{
			{Target: traceAttrSelector("d")},
		},
		Redactions: []*policyv1.TraceRedaction{
			{Target: traceTargetAttr("e")},
			{Target: traceTargetRecordField(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME)},
		},
	})
	require.NoError(t, err)

	assert.Equal(t, googlepolicy.TransformNoMatch, p.TransformTrace(googlepolicy.TraceContext{}))
	assert.Equal(t, googlepolicy.TransformNoMatch, p.TransformTraceStage(googlepolicy.TransformStageUnspecified, googlepolicy.TraceContext{}))
}

func TestMatchers_ANDAndUnconditional(t *testing.T) {
	span, ss, rs := newTestTraceBundle()
	ctx := traceContext(span, ss, rs)

	// Empty matchers applies unconditionally.
	uncond, err := NewPolicyFromProto(&policyv1.TraceTransformPolicy{
		Id:        "uncond",
		Additions: addOps(traceTargetAttr("added"), strVal("yes"), true),
	})
	require.NoError(t, err)
	assert.True(t, uncond.MatchesTrace(ctx))

	// Multiple matchers across span, resource, and scope must all match (AND).
	allMatch, err := NewPolicyFromProto(&policyv1.TraceTransformPolicy{
		Id: "all-match",
		Matchers: []*policyv1.TraceMatcher{
			{
				Target:    recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_KIND),
				Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{Equality: strVal("SERVER")}},
			},
			{
				Target:    resourceAttrTarget("service.name"),
				Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{Equality: strVal("checkout-api")}},
			},
			{
				Target:    scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_NAME),
				Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{Equality: strVal("my.tracer")}},
			},
			{
				Target:    scopeAttrTarget("scope.tag"),
				Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{Equality: strVal("backend")}},
			},
			{
				Target:    spanAttrTarget("metadata", "env"),
				Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{Equality: strVal("prod")}},
			},
		},
		Additions: addOps(traceTargetAttr("matched"), boolVal(true), true),
	})
	require.NoError(t, err)
	assert.True(t, allMatch.MatchesTrace(ctx))
	assert.Equal(t, googlepolicy.TransformModified, allMatch.TransformTrace(ctx))

	// One failing matcher skips all operations.
	oneMismatch, err := NewPolicyFromProto(&policyv1.TraceTransformPolicy{
		Id: "one-mismatch",
		Matchers: []*policyv1.TraceMatcher{
			{
				Target:    resourceAttrTarget("service.name"),
				Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{Equality: strVal("checkout-api")}},
			},
			{
				Target:    spanAttrTarget("http.method"),
				Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{Equality: strVal("POST")}},
			},
		},
		Additions: addOps(traceTargetAttr("should_not_exist"), strVal("bad"), true),
	})
	require.NoError(t, err)
	assert.False(t, oneMismatch.MatchesTrace(ctx))
	assert.Equal(t, googlepolicy.TransformNoMatch, oneMismatch.TransformTrace(ctx))
	_, exists := span.Attributes().Get("should_not_exist")
	assert.False(t, exists)
}

func TestTraceAddition(t *testing.T) {
	t.Run("all scalar value types and bytes isolation", func(t *testing.T) {
		rawBytes := []byte{0xAA, 0xBB}
		pb := &policyv1.TraceTransformPolicy{
			Id: "add-scalars",
			Additions: []*policyv1.TraceAddition{
				{Target: traceTargetAttr("str_k"), Source: &policyv1.TraceAddition_Value{Value: strVal("hello")}, UpsertEnabled: proto.Bool(true)},
				{Target: traceTargetAttr("int_k"), Source: &policyv1.TraceAddition_Value{Value: intVal(-42)}, UpsertEnabled: proto.Bool(true)},
				{Target: traceTargetAttr("dbl_k"), Source: &policyv1.TraceAddition_Value{Value: doubleVal(3.5)}, UpsertEnabled: proto.Bool(true)},
				{Target: traceTargetAttr("bool_k"), Source: &policyv1.TraceAddition_Value{Value: boolVal(true)}, UpsertEnabled: proto.Bool(true)},
				{Target: traceTargetAttr("bytes_k"), Source: &policyv1.TraceAddition_Value{Value: bytesVal(rawBytes)}, UpsertEnabled: proto.Bool(true)},
			},
		}
		p, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		// Mutate caller's slice after compile to verify CompilePathSetter cloned bytes.
		rawBytes[0] = 0x00

		span, ss, rs := newTestTraceBundle()
		assert.Equal(t, googlepolicy.TransformModified, p.TransformTrace(traceContext(span, ss, rs)))

		v, ok := span.Attributes().Get("str_k")
		require.True(t, ok)
		assert.Equal(t, "hello", v.Str())

		v, ok = span.Attributes().Get("int_k")
		require.True(t, ok)
		assert.Equal(t, int64(-42), v.Int())

		v, ok = span.Attributes().Get("dbl_k")
		require.True(t, ok)
		assert.Equal(t, 3.5, v.Double())

		v, ok = span.Attributes().Get("bool_k")
		require.True(t, ok)
		assert.True(t, v.Bool())

		v, ok = span.Attributes().Get("bytes_k")
		require.True(t, ok)
		assert.Equal(t, []byte{0xAA, 0xBB}, v.Bytes().AsRaw())
	})

	t.Run("upsert false preserves existing and upsert true overwrites", func(t *testing.T) {
		pPreserve, err := NewPolicyFromProto(&policyv1.TraceTransformPolicy{
			Id: "add-preserve",
			Additions: []*policyv1.TraceAddition{
				// Nil UpsertEnabled defaults to false.
				{Target: traceTargetAttr("http.method"), Source: &policyv1.TraceAddition_Value{Value: strVal("POST")}},
			},
		})
		require.NoError(t, err)

		span, ss, rs := newTestTraceBundle()
		assert.Equal(t, googlepolicy.TransformNoMatch, pPreserve.TransformTrace(traceContext(span, ss, rs)))
		v, _ := span.Attributes().Get("http.method")
		assert.Equal(t, "GET", v.Str())

		pOverwrite, err := NewPolicyFromProto(&policyv1.TraceTransformPolicy{
			Id:        "add-overwrite",
			Additions: addOps(traceTargetAttr("http.method"), strVal("POST"), true),
		})
		require.NoError(t, err)
		assert.Equal(t, googlepolicy.TransformModified, pOverwrite.TransformTrace(traceContext(span, ss, rs)))
		v, _ = span.Attributes().Get("http.method")
		assert.Equal(t, "POST", v.Str())
	})

	t.Run("nested span attribute path creates intermediate maps and fails open on non-map intermediate", func(t *testing.T) {
		pNested, err := NewPolicyFromProto(&policyv1.TraceTransformPolicy{
			Id:        "add-nested",
			Additions: addOps(traceTargetAttr("gcp", "routing", "tier"), strVal("hot"), false),
		})
		require.NoError(t, err)

		span, ss, rs := newTestTraceBundle()
		assert.Equal(t, googlepolicy.TransformModified, pNested.TransformTrace(traceContext(span, ss, rs)))
		gcpMap, ok := span.Attributes().Get("gcp")
		require.True(t, ok)
		routingMap, ok := gcpMap.Map().Get("routing")
		require.True(t, ok)
		tier, ok := routingMap.Map().Get("tier")
		require.True(t, ok)
		assert.Equal(t, "hot", tier.Str())

		// Intermediate "http.method" is a scalar string -> fails open even with upsert_enabled: true.
		pNonMap, err := NewPolicyFromProto(&policyv1.TraceTransformPolicy{
			Id:        "add-non-map-intermediate",
			Additions: addOps(traceTargetAttr("http.method", "nested"), strVal("bad"), true),
		})
		require.NoError(t, err)
		assert.Equal(t, googlepolicy.TransformNoMatch, pNonMap.TransformTrace(traceContext(span, ss, rs)))
		methodVal, ok := span.Attributes().Get("http.method")
		require.True(t, ok)
		assert.Equal(t, pcommon.ValueTypeStr, methodVal.Type())
		assert.Equal(t, "GET", methodVal.Str())
	})

	t.Run("span record field NAME add fallback vs overwrite", func(t *testing.T) {
		pFallback, err := NewPolicyFromProto(&policyv1.TraceTransformPolicy{
			Id:        "add-name-fallback",
			Additions: addOps(traceTargetRecordField(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME), strVal("unnamed"), false),
		})
		require.NoError(t, err)

		pOverwrite, err := NewPolicyFromProto(&policyv1.TraceTransformPolicy{
			Id:        "add-name-overwrite",
			Additions: addOps(traceTargetRecordField(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME), strVal("normalized-span"), true),
		})
		require.NoError(t, err)

		// Existing name preserved when upsert_enabled: false.
		span, ss, rs := newTestTraceBundle()
		assert.Equal(t, googlepolicy.TransformNoMatch, pFallback.TransformTrace(traceContext(span, ss, rs)))
		assert.Equal(t, "GET /users/12345", span.Name())

		// Empty name treated as absent when upsert_enabled: false.
		span.SetName("")
		assert.Equal(t, googlepolicy.TransformModified, pFallback.TransformTrace(traceContext(span, ss, rs)))
		assert.Equal(t, "unnamed", span.Name())

		// Overwrite replaces existing name when upsert_enabled: true.
		assert.Equal(t, googlepolicy.TransformModified, pOverwrite.TransformTrace(traceContext(span, ss, rs)))
		assert.Equal(t, "normalized-span", span.Name())
	})
}

func TestTraceRemoval(t *testing.T) {
	p, err := NewPolicyFromProto(&policyv1.TraceTransformPolicy{
		Id: "remove-attrs",
		Removals: []*policyv1.TraceRemoval{
			{Target: traceAttrSelector("feature.enabled")},
			{Target: traceAttrSelector("metadata", "env")},
			{Target: traceAttrSelector("does.not.exist", "leaf")},
			{Target: traceAttrSelector("http.method", "non_map_child")},
		},
	})
	require.NoError(t, err)

	span, ss, rs := newTestTraceBundle()
	assert.Equal(t, googlepolicy.TransformModified, p.TransformTrace(traceContext(span, ss, rs)))

	_, ok := span.Attributes().Get("feature.enabled")
	assert.False(t, ok)

	meta, ok := span.Attributes().Get("metadata")
	require.True(t, ok)
	_, ok = meta.Map().Get("env")
	assert.False(t, ok)

	// Missing paths did not create intermediate maps.
	_, ok = span.Attributes().Get("does.not.exist")
	assert.False(t, ok)

	// Second run is a no-op.
	assert.Equal(t, googlepolicy.TransformNoMatch, p.TransformTrace(traceContext(span, ss, rs)))
}

func TestTraceRenaming(t *testing.T) {
	t.Run("flat and nested rename preserving all value types", func(t *testing.T) {
		p, err := NewPolicyFromProto(&policyv1.TraceTransformPolicy{
			Id: "rename-basic",
			Renamings: []*policyv1.TraceRenaming{
				{Source: traceAttrSelector("http.method"), Target: traceAttrSelector("http.request.method"), UpsertEnabled: proto.Bool(false)},
				{Source: traceAttrSelector("metadata", "env"), Target: traceAttrSelector("deployment", "environment"), UpsertEnabled: proto.Bool(false)},
				{Source: traceAttrSelector("http.status_code"), Target: traceAttrSelector("renamed.int")},
				{Source: traceAttrSelector("latency_seconds"), Target: traceAttrSelector("renamed.double")},
				{Source: traceAttrSelector("feature.enabled"), Target: traceAttrSelector("renamed.bool")},
				{Source: traceAttrSelector("binary.id"), Target: traceAttrSelector("renamed.bytes")},
				{Source: traceAttrSelector("tags_slice"), Target: traceAttrSelector("renamed.slice")},
				{Source: traceAttrSelector("nested_map"), Target: traceAttrSelector("renamed.map")},
				{Source: traceAttrSelector("empty_val"), Target: traceAttrSelector("renamed.empty")},
			},
		})
		require.NoError(t, err)

		span, ss, rs := newTestTraceBundle()
		sl := span.Attributes().PutEmptySlice("tags_slice")
		sl.AppendEmpty().SetStr("a")
		sl.AppendEmpty().SetInt(7)
		nm := span.Attributes().PutEmptyMap("nested_map")
		nm.PutStr("k", "v")
		span.Attributes().PutEmpty("empty_val")

		assert.Equal(t, googlepolicy.TransformModified, p.TransformTrace(traceContext(span, ss, rs)))

		_, ok := span.Attributes().Get("http.method")
		assert.False(t, ok)
		v, ok := span.Attributes().Get("http.request.method")
		require.True(t, ok)
		assert.Equal(t, "GET", v.Str())

		meta, _ := span.Attributes().Get("metadata")
		_, ok = meta.Map().Get("env")
		assert.False(t, ok)
		dep, ok := span.Attributes().Get("deployment")
		require.True(t, ok)
		env, ok := dep.Map().Get("environment")
		require.True(t, ok)
		assert.Equal(t, "prod", env.Str())

		vInt, ok := span.Attributes().Get("renamed.int")
		require.True(t, ok)
		assert.Equal(t, pcommon.ValueTypeInt, vInt.Type())
		assert.Equal(t, int64(200), vInt.Int())

		vDbl, ok := span.Attributes().Get("renamed.double")
		require.True(t, ok)
		assert.Equal(t, pcommon.ValueTypeDouble, vDbl.Type())
		assert.Equal(t, 1.25, vDbl.Double())

		vBool, ok := span.Attributes().Get("renamed.bool")
		require.True(t, ok)
		assert.Equal(t, pcommon.ValueTypeBool, vBool.Type())
		assert.True(t, vBool.Bool())

		vBytes, ok := span.Attributes().Get("renamed.bytes")
		require.True(t, ok)
		assert.Equal(t, pcommon.ValueTypeBytes, vBytes.Type())
		assert.Equal(t, []byte{0x01, 0x02, 0x03}, vBytes.Bytes().AsRaw())

		vSlice, ok := span.Attributes().Get("renamed.slice")
		require.True(t, ok)
		assert.Equal(t, pcommon.ValueTypeSlice, vSlice.Type())
		require.Equal(t, 2, vSlice.Slice().Len())
		assert.Equal(t, "a", vSlice.Slice().At(0).Str())
		assert.Equal(t, int64(7), vSlice.Slice().At(1).Int())

		vMap, ok := span.Attributes().Get("renamed.map")
		require.True(t, ok)
		assert.Equal(t, pcommon.ValueTypeMap, vMap.Type())
		mv, ok := vMap.Map().Get("k")
		require.True(t, ok)
		assert.Equal(t, "v", mv.Str())

		vEmpty, ok := span.Attributes().Get("renamed.empty")
		require.True(t, ok)
		assert.Equal(t, pcommon.ValueTypeEmpty, vEmpty.Type())
	})

	t.Run("same path is no-op and missing source is no-op", func(t *testing.T) {
		pSame, err := NewPolicyFromProto(&policyv1.TraceTransformPolicy{
			Id:        "rename-same",
			Renamings: renameOps(traceAttrSelector("http.method"), traceAttrSelector("http.method"), true),
		})
		require.NoError(t, err)

		pMissing, err := NewPolicyFromProto(&policyv1.TraceTransformPolicy{
			Id:        "rename-missing",
			Renamings: renameOps(traceAttrSelector("missing"), traceAttrSelector("dest"), true),
		})
		require.NoError(t, err)

		span, ss, rs := newTestTraceBundle()
		assert.Equal(t, googlepolicy.TransformNoMatch, pSame.TransformTrace(traceContext(span, ss, rs)))
		v, ok := span.Attributes().Get("http.method")
		require.True(t, ok)
		assert.Equal(t, "GET", v.Str())

		assert.Equal(t, googlepolicy.TransformNoMatch, pMissing.TransformTrace(traceContext(span, ss, rs)))
		_, ok = span.Attributes().Get("dest")
		assert.False(t, ok)
	})

	t.Run("upsert false and nil default skip existing target and upsert true overwrites", func(t *testing.T) {
		pSkipNil, err := NewPolicyFromProto(&policyv1.TraceTransformPolicy{
			Id: "rename-skip-nil",
			Renamings: []*policyv1.TraceRenaming{
				// Nil UpsertEnabled defaults to false.
				{Source: traceAttrSelector("http.method"), Target: traceAttrSelector("http.url")},
			},
		})
		require.NoError(t, err)

		span, ss, rs := newTestTraceBundle()
		assert.Equal(t, googlepolicy.TransformNoMatch, pSkipNil.TransformTrace(traceContext(span, ss, rs)))
		srcV, ok := span.Attributes().Get("http.method")
		require.True(t, ok)
		assert.Equal(t, "GET", srcV.Str())
		tgtV, ok := span.Attributes().Get("http.url")
		require.True(t, ok)
		assert.Contains(t, tgtV.Str(), "https://example.com")

		pSkip, err := NewPolicyFromProto(&policyv1.TraceTransformPolicy{
			Id:        "rename-skip",
			Renamings: renameOps(traceAttrSelector("http.method"), traceAttrSelector("http.url"), false),
		})
		require.NoError(t, err)

		assert.Equal(t, googlepolicy.TransformNoMatch, pSkip.TransformTrace(traceContext(span, ss, rs)))
		srcV, ok = span.Attributes().Get("http.method")
		require.True(t, ok)
		assert.Equal(t, "GET", srcV.Str())
		tgtV, ok = span.Attributes().Get("http.url")
		require.True(t, ok)
		assert.Contains(t, tgtV.Str(), "https://example.com")

		pOverwrite, err := NewPolicyFromProto(&policyv1.TraceTransformPolicy{
			Id:        "rename-overwrite",
			Renamings: renameOps(traceAttrSelector("http.method"), traceAttrSelector("http.url"), true),
		})
		require.NoError(t, err)
		assert.Equal(t, googlepolicy.TransformModified, pOverwrite.TransformTrace(traceContext(span, ss, rs)))
		_, ok = span.Attributes().Get("http.method")
		assert.False(t, ok)
		tgtV, ok = span.Attributes().Get("http.url")
		require.True(t, ok)
		assert.Equal(t, "GET", tgtV.Str())
	})

	t.Run("non-map intermediate on target fails open and preserves source", func(t *testing.T) {
		p, err := NewPolicyFromProto(&policyv1.TraceTransformPolicy{
			Id:        "rename-non-map-intermediate",
			Renamings: renameOps(traceAttrSelector("http.method"), traceAttrSelector("http.status_code", "child"), true),
		})
		require.NoError(t, err)

		span, ss, rs := newTestTraceBundle()
		assert.Equal(t, googlepolicy.TransformNoMatch, p.TransformTrace(traceContext(span, ss, rs)))
		srcV, ok := span.Attributes().Get("http.method")
		require.True(t, ok)
		assert.Equal(t, "GET", srcV.Str())
		sc, ok := span.Attributes().Get("http.status_code")
		require.True(t, ok)
		assert.Equal(t, int64(200), sc.Int())
	})
}

func TestTraceRedaction(t *testing.T) {
	t.Run("regex redaction with capture groups and default replacement", func(t *testing.T) {
		p, err := NewPolicyFromProto(&policyv1.TraceTransformPolicy{
			Id: "redact-regex",
			Redactions: []*policyv1.TraceRedaction{
				{
					Target:  traceTargetAttr("http.url"),
					Pattern: &policyv1.TraceRedaction_Regex{Regex: `(token=)[^&]+`},
					Mask:    &policyv1.TraceRedaction_Replacement{Replacement: `${1}[REDACTED_TOKEN]`},
				},
				{
					// Mask unset -> defaults to "[REDACTED]".
					Target:  traceTargetRecordField(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME),
					Pattern: &policyv1.TraceRedaction_Regex{Regex: `\d+`},
				},
				{
					// Nested span attribute path regex redaction.
					Target:  traceTargetAttr("metadata", "env"),
					Pattern: &policyv1.TraceRedaction_Regex{Regex: `^pr`},
					Mask:    &policyv1.TraceRedaction_Replacement{Replacement: "PR"},
				},
			},
		})
		require.NoError(t, err)

		span, ss, rs := newTestTraceBundle()
		assert.Equal(t, googlepolicy.TransformModified, p.TransformTrace(traceContext(span, ss, rs)))

		u, _ := span.Attributes().Get("http.url")
		assert.Equal(t, "https://example.com/checkout?token=[REDACTED_TOKEN]&user=42", u.Str())
		assert.Equal(t, "GET /users/[REDACTED]", span.Name())
		meta, _ := span.Attributes().Get("metadata")
		envVal, ok := meta.Map().Get("env")
		require.True(t, ok)
		assert.Equal(t, "PRod", envVal.Str())

		// Re-running with no further match returns TransformNoMatch.
		pNoMatch, err := NewPolicyFromProto(&policyv1.TraceTransformPolicy{
			Id:         "redact-no-match",
			Redactions: redactOps(traceTargetAttr("http.url"), `password=\w+`, "[REDACTED]"),
		})
		require.NoError(t, err)
		assert.Equal(t, googlepolicy.TransformNoMatch, pNoMatch.TransformTrace(traceContext(span, ss, rs)))
	})

	t.Run("regex redaction explicit empty replacement strips matched text and skips non-string attributes", func(t *testing.T) {
		p, err := NewPolicyFromProto(&policyv1.TraceTransformPolicy{
			Id: "redact-strip",
			Redactions: []*policyv1.TraceRedaction{
				{
					Target:  traceTargetAttr("http.url"),
					Pattern: &policyv1.TraceRedaction_Regex{Regex: `\?.*$`},
					Mask:    &policyv1.TraceRedaction_Replacement{Replacement: ""},
				},
				{
					// Non-string attribute -> no-op when regex is set.
					Target:  traceTargetAttr("http.status_code"),
					Pattern: &policyv1.TraceRedaction_Regex{Regex: `\d+`},
					Mask:    &policyv1.TraceRedaction_Replacement{Replacement: "X"},
				},
			},
		})
		require.NoError(t, err)

		span, ss, rs := newTestTraceBundle()
		assert.Equal(t, googlepolicy.TransformModified, p.TransformTrace(traceContext(span, ss, rs)))
		u, _ := span.Attributes().Get("http.url")
		assert.Equal(t, "https://example.com/checkout", u.Str())
		sc, _ := span.Attributes().Get("http.status_code")
		assert.Equal(t, pcommon.ValueTypeInt, sc.Type())
		assert.Equal(t, int64(200), sc.Int())
	})

	t.Run("whole-field redaction across all value types, nested paths, empty replacement, and span name", func(t *testing.T) {
		p, err := NewPolicyFromProto(&policyv1.TraceTransformPolicy{
			Id: "redact-whole",
			Redactions: []*policyv1.TraceRedaction{
				{Target: traceTargetAttr("http.status_code")},
				{Target: traceTargetAttr("latency_seconds")},
				{Target: traceTargetAttr("feature.enabled")},
				{Target: traceTargetAttr("binary.id")},
				{Target: traceTargetAttr("tags_slice")},
				{Target: traceTargetAttr("nested_map")},
				{Target: traceTargetAttr("metadata", "env")},
				{Target: traceTargetAttr("empty_str")},
				{Target: traceTargetAttr("null_attr")},
				{Target: traceTargetAttr("missing_attr")},
				{Target: traceTargetRecordField(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME)},
			},
		})
		require.NoError(t, err)

		span, ss, rs := newTestTraceBundle()
		span.Attributes().PutEmptySlice("tags_slice").AppendEmpty().SetStr("secret")
		span.Attributes().PutEmptyMap("nested_map").PutStr("k", "v")
		span.Attributes().PutStr("empty_str", "")
		span.Attributes().PutEmpty("null_attr")

		assert.Equal(t, googlepolicy.TransformModified, p.TransformTrace(traceContext(span, ss, rs)))

		for _, key := range []string{"http.status_code", "latency_seconds", "feature.enabled", "binary.id", "tags_slice", "nested_map", "empty_str"} {
			v, ok := span.Attributes().Get(key)
			require.True(t, ok, "attribute %q must exist", key)
			assert.Equal(t, pcommon.ValueTypeStr, v.Type(), "attribute %q must become string", key)
			assert.Equal(t, DefaultRedactionReplacement, v.Str(), "attribute %q must equal default replacement", key)
		}

		meta, ok := span.Attributes().Get("metadata")
		require.True(t, ok)
		envVal, ok := meta.Map().Get("env")
		require.True(t, ok)
		assert.Equal(t, DefaultRedactionReplacement, envVal.Str())

		na, _ := span.Attributes().Get("null_attr")
		assert.Equal(t, pcommon.ValueTypeEmpty, na.Type(), "ValueTypeEmpty must remain a no-op")

		assert.Equal(t, DefaultRedactionReplacement, span.Name())

		// Re-running when all targets already hold "[REDACTED]" is a no-op.
		assert.Equal(t, googlepolicy.TransformNoMatch, p.TransformTrace(traceContext(span, ss, rs)))

		// Whole-field redaction with explicit empty replacement ("") clears values and is idempotent on 2nd run.
		pEmptyRepl, err := NewPolicyFromProto(&policyv1.TraceTransformPolicy{
			Id: "redact-whole-empty-replacement",
			Redactions: []*policyv1.TraceRedaction{
				{
					Target: traceTargetAttr("http.method"),
					Mask:   &policyv1.TraceRedaction_Replacement{Replacement: ""},
				},
				{
					Target: traceTargetAttr("metadata", "env"),
					Mask:   &policyv1.TraceRedaction_Replacement{Replacement: ""},
				},
				{
					Target: traceTargetRecordField(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME),
					Mask:   &policyv1.TraceRedaction_Replacement{Replacement: ""},
				},
			},
		})
		require.NoError(t, err)
		span2, ss2, rs2 := newTestTraceBundle()
		assert.Equal(t, googlepolicy.TransformModified, pEmptyRepl.TransformTrace(traceContext(span2, ss2, rs2)))
		m2, ok := span2.Attributes().Get("http.method")
		require.True(t, ok)
		assert.Equal(t, "", m2.Str())
		meta2, _ := span2.Attributes().Get("metadata")
		env2, ok := meta2.Map().Get("env")
		require.True(t, ok)
		assert.Equal(t, "", env2.Str())
		assert.Equal(t, "", span2.Name())
		assert.Equal(t, googlepolicy.TransformNoMatch, pEmptyRepl.TransformTrace(traceContext(span2, ss2, rs2)))

		// Empty span name is a no-op for whole-field redaction.
		pNameOnly, err := NewPolicyFromProto(&policyv1.TraceTransformPolicy{
			Id:         "redact-empty-name",
			Redactions: []*policyv1.TraceRedaction{{Target: traceTargetRecordField(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME)}},
		})
		require.NoError(t, err)
		span.SetName("")
		assert.Equal(t, googlepolicy.TransformNoMatch, pNameOnly.TransformTrace(traceContext(span, ss, rs)))
		assert.Equal(t, "", span.Name())
	})
}

func TestCombinedMultiStageExecutionOrder(t *testing.T) {
	// Single combined policy executing all 4 stages in order:
	// 1. Rename legacy_url -> http.url (upsert: false)
	// 2. Add fallback http.url = "unknown" (upsert: false -> skipped because Stage 1 populated http.url),
	//    add temp_debug = "secret" (upsert: true), and add audit.note = "token=abc" (upsert: true)
	// 3. Remove temp_debug (removes what Stage 2 added)
	// 4. Redact query string on http.url (scrubs what Stage 1 renamed) and redact token in audit.note (scrubs what Stage 2 added)
	p, err := NewPolicyFromProto(&policyv1.TraceTransformPolicy{
		Id: "combined-stages",
		Renamings: []*policyv1.TraceRenaming{
			{
				Source:        traceAttrSelector("legacy_url"),
				Target:        traceAttrSelector("http.url"),
				UpsertEnabled: proto.Bool(false),
			},
		},
		Additions: []*policyv1.TraceAddition{
			{
				Target:        traceTargetAttr("http.url"),
				Source:        &policyv1.TraceAddition_Value{Value: strVal("unknown")},
				UpsertEnabled: proto.Bool(false),
			},
			{
				Target:        traceTargetAttr("temp_debug"),
				Source:        &policyv1.TraceAddition_Value{Value: strVal("secret")},
				UpsertEnabled: proto.Bool(true),
			},
			{
				Target:        traceTargetAttr("audit.note"),
				Source:        &policyv1.TraceAddition_Value{Value: strVal("token=abc")},
				UpsertEnabled: proto.Bool(true),
			},
		},
		Removals: []*policyv1.TraceRemoval{
			{Target: traceAttrSelector("temp_debug")},
		},
		Redactions: []*policyv1.TraceRedaction{
			{
				Target:  traceTargetAttr("http.url"),
				Pattern: &policyv1.TraceRedaction_Regex{Regex: `\?.*$`},
				Mask:    &policyv1.TraceRedaction_Replacement{Replacement: "?[REDACTED]"},
			},
			{
				Target:  traceTargetAttr("audit.note"),
				Pattern: &policyv1.TraceRedaction_Regex{Regex: `token=\w+`},
				Mask:    &policyv1.TraceRedaction_Replacement{Replacement: "token=[REDACTED]"},
			},
		},
	})
	require.NoError(t, err)

	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	ss := rs.ScopeSpans().AppendEmpty()
	span := ss.Spans().AppendEmpty()
	span.Attributes().PutStr("legacy_url", "https://api.example.com/pay?card=4111")

	assert.Equal(t, googlepolicy.TransformModified, p.TransformTrace(traceContext(span, ss, rs)))

	_, hasLegacy := span.Attributes().Get("legacy_url")
	assert.False(t, hasLegacy)
	_, hasTemp := span.Attributes().Get("temp_debug")
	assert.False(t, hasTemp)
	urlAttr, ok := span.Attributes().Get("http.url")
	require.True(t, ok)
	assert.Equal(t, "https://api.example.com/pay?[REDACTED]", urlAttr.Str())
	auditAttr, ok := span.Attributes().Get("audit.note")
	require.True(t, ok)
	assert.Equal(t, "token=[REDACTED]", auditAttr.Str())
}

func TestMutationScope_ReadOnlyParentsAndSubfieldsPreserved(t *testing.T) {
	// Per TraceTransformPolicy contract, mutations apply strictly to Span.Name and
	// Span.Attributes; shared parent containers (Resource, InstrumentationScope),
	// Span.Events, Span.Links, and Span.Status are never mutated.
	p, err := NewPolicyFromProto(&policyv1.TraceTransformPolicy{
		Id: "scope-isolation",
		Redactions: []*policyv1.TraceRedaction{
			{Target: traceTargetAttr("exception.message")},
			{Target: traceTargetAttr("http.url")},
			{Target: traceTargetRecordField(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME)},
		},
	})
	require.NoError(t, err)

	span, ss, rs := newTestTraceBundle()
	rs.Resource().Attributes().PutStr("http.url", "resource-untouched")
	ss.Scope().Attributes().PutStr("http.url", "scope-untouched")
	span.Attributes().PutStr("exception.message", "span-attr-secret")
	span.Status().SetCode(ptrace.StatusCodeError)
	span.Status().SetMessage("status-secret")

	ev := span.Events().AppendEmpty()
	ev.SetName("exception")
	ev.Attributes().PutStr("exception.message", "event-secret")

	lnk := span.Links().AppendEmpty()
	lnk.Attributes().PutStr("http.url", "link-secret")

	assert.Equal(t, googlepolicy.TransformModified, p.TransformTrace(traceContext(span, ss, rs)))

	// Span.Name and Span.Attributes were redacted.
	assert.Equal(t, DefaultRedactionReplacement, span.Name())
	spanExc, ok := span.Attributes().Get("exception.message")
	require.True(t, ok)
	assert.Equal(t, DefaultRedactionReplacement, spanExc.Str())
	spanURL, ok := span.Attributes().Get("http.url")
	require.True(t, ok)
	assert.Equal(t, DefaultRedactionReplacement, spanURL.Str())

	// Resource, InstrumentationScope, Span.Events, Span.Links, and Span.Status remain intact.
	resURL, ok := rs.Resource().Attributes().Get("http.url")
	require.True(t, ok)
	assert.Equal(t, "resource-untouched", resURL.Str())
	scopeURL, ok := ss.Scope().Attributes().Get("http.url")
	require.True(t, ok)
	assert.Equal(t, "scope-untouched", scopeURL.Str())
	assert.Equal(t, ptrace.StatusCodeError, span.Status().Code())
	assert.Equal(t, "status-secret", span.Status().Message())
	evExc, ok := span.Events().At(0).Attributes().Get("exception.message")
	require.True(t, ok)
	assert.Equal(t, "event-secret", evExc.Str())
	lnkURL, ok := span.Links().At(0).Attributes().Get("http.url")
	require.True(t, ok)
	assert.Equal(t, "link-secret", lnkURL.Str())
}

func TestTraceRedactionRE2Compatibility(t *testing.T) {
	t.Run("unsupported valid RE2 returns ErrPolicyUnsupportedRegex and isolates in FailedPolicies", func(t *testing.T) {
		unsupported := &policyv1.TraceTransformPolicy{
			Id:         "p-trace-unsupported",
			Redactions: redactOps(traceTargetAttr("http.url"), `(?P<α>abc)`, "X"),
		}
		_, err := NewPolicyFromProto(unsupported)
		require.ErrorIs(t, err, googlepolicy.ErrPolicyUnsupportedRegex)

		ps, err := googlepolicy.MakePolicySetFromProtos("test-ps", "rev1", []proto.Message{unsupported})
		require.Error(t, err)
		assert.Empty(t, ps.Policies)
		require.Len(t, ps.FailedPolicies, 1)
		assert.Equal(t, googlepolicy.PolicyClassTransformation, ps.FailedPolicies[0].Class)
		assert.ErrorIs(t, ps.FailedPolicies[0].Err, googlepolicy.ErrPolicyUnsupportedRegex)
	})

	t.Run("unsupported RE2 does not mask invalid redaction, immutable target, or matcher", func(t *testing.T) {
		cases := []struct {
			name   string
			policy *policyv1.TraceTransformPolicy
		}{
			{
				name: "later invalid regex",
				policy: &policyv1.TraceTransformPolicy{
					Id: "p-trace-mixed",
					Redactions: []*policyv1.TraceRedaction{
						{Target: traceTargetAttr("a"), Pattern: &policyv1.TraceRedaction_Regex{Regex: `\C`}},
						{Target: traceTargetAttr("b"), Pattern: &policyv1.TraceRedaction_Regex{Regex: `\p{ASCII}`}},
					},
				},
			},
			{
				name: "immutable record field target",
				policy: &policyv1.TraceTransformPolicy{
					Id:         "p-trace-immutable",
					Redactions: redactOps(traceTargetRecordField(policyv1.SpanRecordField_SPAN_RECORD_FIELD_TRACE_ID), `\C`, "X"),
				},
			},
			{
				name: "invalid matcher",
				policy: &policyv1.TraceTransformPolicy{
					Id: "p-trace-bad-matcher",
					Matchers: []*policyv1.TraceMatcher{
						{Target: spanAttrTarget("a")},
					},
					Redactions: redactOps(traceTargetAttr("a"), `(?P<α>abc)`, "X"),
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := NewPolicyFromProto(tc.policy)
				require.Error(t, err)
				assert.NotErrorIs(t, err, googlepolicy.ErrPolicyUnsupportedRegex)
			})
		}
	})
}
