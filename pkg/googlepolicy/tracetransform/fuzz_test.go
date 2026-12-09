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
	"bytes"
	"encoding/json"
	"math"
	"testing"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

func buildFuzzTraceContexts(spanName, attrKey, attrStr string, spanKind int32, attrInt int64, attrFloat float64, attrBool bool) []googlepolicy.TraceContext {
	span, ss, rs := newTestTraceBundle()

	edgeTraces := ptrace.NewTraces()
	edgeRS := edgeTraces.ResourceSpans().AppendEmpty()
	edgeSS := edgeRS.ScopeSpans().AppendEmpty()
	edgeSpan := edgeSS.Spans().AppendEmpty()
	edgeAttrs := edgeSpan.Attributes()
	edgeAttrs.PutDouble("nan_val", math.NaN())
	edgeAttrs.PutDouble("pos_inf", math.Inf(1))
	edgeAttrs.PutDouble("neg_inf", math.Inf(-1))
	edgeAttrs.PutEmpty("null_key")
	edgeAttrs.PutStr("empty_str", "")
	edgeAttrs.PutEmptySlice("empty_slice")
	edgeAttrs.PutEmptyMap("empty_map")

	return []googlepolicy.TraceContext{
		traceContext(span, ss, rs),
		traceContext(edgeSpan, edgeSS, edgeRS),
		{},
		dynamicTraceContext(spanName, attrKey, attrStr, spanKind, attrInt, attrFloat, attrBool),
	}
}

func dynamicTraceContext(spanName, attrKey, attrStr string, spanKind int32, attrInt int64, attrFloat float64, attrBool bool) googlepolicy.TraceContext {
	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	rs.Resource().Attributes().PutStr(attrKey, attrStr)

	ss := rs.ScopeSpans().AppendEmpty()
	ss.Scope().SetName(attrStr)

	span := ss.Spans().AppendEmpty()
	span.SetName(spanName)
	span.SetKind(ptrace.SpanKind(spanKind))

	attrs := span.Attributes()
	attrs.PutStr(attrKey, attrStr)
	attrs.PutInt("int_attr", attrInt)
	attrs.PutDouble("float_attr", attrFloat)
	attrs.PutBool("bool_attr", attrBool)

	return traceContext(span, ss, rs)
}

func serializeTraceContext(ctx googlepolicy.TraceContext) ([]byte, error) {
	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	rs.SetSchemaUrl(ctx.ResourceSchemaURL)
	if ctx.Resource != (pcommon.Resource{}) {
		ctx.Resource.CopyTo(rs.Resource())
	}
	ss := rs.ScopeSpans().AppendEmpty()
	ss.SetSchemaUrl(ctx.ScopeSchemaURL)
	if ctx.Scope != (pcommon.InstrumentationScope{}) {
		ctx.Scope.CopyTo(ss.Scope())
	}
	if ctx.Span != (ptrace.Span{}) {
		ctx.Span.CopyTo(ss.Spans().AppendEmpty())
	}
	var m ptrace.ProtoMarshaler
	return m.MarshalTraces(td)
}

func fuzzTraceTransformSeedPolicies() []*policyv1.TraceTransformPolicy {
	return []*policyv1.TraceTransformPolicy{
		{
			Id: "projects/123/locations/us-central1/policySets/ps-1/policies/enrich-span-attrs",
			Matchers: []*policyv1.TraceMatcher{
				{
					Target:    recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Glob{Glob: "GET*"}},
				},
			},
			Additions: []*policyv1.TraceAddition{
				{
					Target:        traceTargetAttr("tier"),
					Source:        &policyv1.TraceAddition_Value{Value: strVal("critical")},
					UpsertEnabled: proto.Bool(true),
				},
				{
					Target:        traceTargetAttr("gcp", "routing", "destination"),
					Source:        &policyv1.TraceAddition_Value{Value: strVal("trace-store")},
					UpsertEnabled: proto.Bool(false),
				},
			},
		},
		{
			Id: "combined-multistage-normalize-and-scrub",
			Matchers: []*policyv1.TraceMatcher{
				{
					Target:    spanAttrTarget("http.method"),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{Existence: &emptypb.Empty{}}},
				},
			},
			Renamings: []*policyv1.TraceRenaming{
				{
					Source:        traceAttrSelector("http.method"),
					Target:        traceAttrSelector("http.request.method"),
					UpsertEnabled: proto.Bool(false),
				},
			},
			Additions: []*policyv1.TraceAddition{
				{
					Target:        traceTargetAttr("http.request.method"),
					Source:        &policyv1.TraceAddition_Value{Value: strVal("UNKNOWN")},
					UpsertEnabled: proto.Bool(false),
				},
			},
			Removals: []*policyv1.TraceRemoval{
				{Target: traceAttrSelector("feature.enabled")},
			},
			Redactions: []*policyv1.TraceRedaction{
				{
					Target:  traceTargetRecordField(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME),
					Pattern: &policyv1.TraceRedaction_Regex{Regex: `\d+`},
					Mask:    &policyv1.TraceRedaction_Replacement{Replacement: "[REDACTED]"},
				},
			},
		},
		{
			Id: "set-span-name",
			Matchers: []*policyv1.TraceMatcher{
				{
					Target:    recordFieldTarget(policyv1.SpanRecordField_SPAN_RECORD_FIELD_KIND),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{Equality: strVal("SERVER")}},
				},
			},
			Additions: []*policyv1.TraceAddition{
				{
					Target:        traceTargetRecordField(policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME),
					Source:        &policyv1.TraceAddition_Value{Value: strVal("normalized")},
					UpsertEnabled: proto.Bool(true),
				},
			},
		},
		{
			Id: "redact-whole-attr",
			Redactions: []*policyv1.TraceRedaction{
				{
					Target: traceTargetAttr("http.url"),
				},
			},
		},
	}
}

func verifyCompiledTraceTransformPolicy(t *testing.T, p googlepolicy.Policy, contexts []googlepolicy.TraceContext) []googlepolicy.TransformResult {
	t.Helper()
	if err := p.Validate(); err != nil {
		t.Fatalf("compiled policy failed Validate(): %v", err)
	}
	if p.PolicyName() == "" {
		t.Fatal("compiled policy has empty PolicyName()")
	}
	if p.PolicyType() != PolicyType {
		t.Fatalf("unexpected PolicyType(): %q", p.PolicyType())
	}
	if p.PolicyClass() != googlepolicy.PolicyClassTransformation {
		t.Fatalf("unexpected PolicyClass(): %q", p.PolicyClass())
	}

	eval, ok := p.(googlepolicy.TraceTransformPolicyEvaluator)
	if !ok {
		t.Fatalf("policy %T does not implement TraceTransformPolicyEvaluator", p)
	}
	if _, ok := p.(*Policy); !ok {
		t.Fatalf("unexpected concrete policy type %T", p)
	}

	results := make([]googlepolicy.TransformResult, len(contexts))
	for i, ctx := range contexts {
		res := eval.TransformTrace(ctx)
		switch res {
		case googlepolicy.TransformNoMatch, googlepolicy.TransformModified:
		default:
			t.Fatalf("TransformTrace returned unknown TransformResult %v", res)
		}
		if ctx == (googlepolicy.TraceContext{}) && res != googlepolicy.TransformNoMatch {
			t.Fatalf("TransformTrace on zero TraceContext returned %v, want TransformNoMatch", res)
		}
		results[i] = res
	}
	return results
}

func FuzzTraceTransformPolicy(f *testing.F) {
	f.Add([]byte{}, "", "", "", int32(0), int64(0), float64(0), false)
	for _, seed := range fuzzTraceTransformSeedPolicies() {
		if _, err := NewPolicyFromProto(seed); err != nil {
			f.Fatalf("invalid seed policy %q: %v", seed.GetId(), err)
		}
		wireBytes, err := proto.Marshal(seed)
		if err != nil {
			f.Fatalf("proto.Marshal seed %q: %v", seed.GetId(), err)
		}
		f.Add(wireBytes, "GET /users/123", "cloud.zone", "us-central1-a", int32(ptrace.SpanKindServer), int64(200), 1.25, true)
		jsonBytes, err := protojson.Marshal(seed)
		if err != nil {
			f.Fatalf("protojson.Marshal seed %q: %v", seed.GetId(), err)
		}
		f.Add(jsonBytes, "GET /users/123", "cloud.zone", "us-central1-a", int32(ptrace.SpanKindServer), int64(200), 1.25, true)
	}

	f.Fuzz(func(t *testing.T, data []byte, spanName, attrKey, attrStr string, spanKind int32, attrInt int64, attrFloat float64, attrBool bool) {
		newContexts := func() []googlepolicy.TraceContext {
			return buildFuzzTraceContexts(spanName, attrKey, attrStr, spanKind, attrInt, attrFloat, attrBool)
		}

		pb := &policyv1.TraceTransformPolicy{}
		if err := proto.Unmarshal(data, pb); err == nil {
			ps, err := googlepolicy.MakePolicySetFromProtos("fuzz-policy-set", "fuzz-rev", []proto.Message{pb})
			if err == nil {
				if len(ps.Policies) != 1 {
					t.Fatalf("expected 1 compiled policy, got %d", len(ps.Policies))
				}
				for _, entry := range ps.Policies {
					protoCtxs := newContexts()
					protoResults := verifyCompiledTraceTransformPolicy(t, entry.PolicyObj, protoCtxs)

					if rtBytes, err := protojson.Marshal(pb); err == nil {
						var rtMap map[string]any
						if err := json.Unmarshal(rtBytes, &rtMap); err == nil && rtMap != nil {
							rtMap["type"] = PolicyType
							rtPS, err := googlepolicy.MakePolicySet("fuzz-rev", []map[string]any{rtMap})
							rtEntry, ok := rtPS.Policies[entry.PolicyObj.PolicyName()]
							if err != nil || len(rtPS.Policies) != 1 || !ok {
								t.Fatalf("protojson round-trip failed MakePolicySet: err=%v, len=%d, ok=%v", err, len(rtPS.Policies), ok)
							}
							jsonCtxs := newContexts()
							jsonResults := verifyCompiledTraceTransformPolicy(t, rtEntry.PolicyObj, jsonCtxs)
							for i := range protoCtxs {
								if got, want := jsonResults[i], protoResults[i]; got != want {
									t.Fatalf("context[%d] TransformResult mismatch between proto (%v) and JSON (%v)", i, want, got)
								}
								protoBytes, err := serializeTraceContext(protoCtxs[i])
								if err != nil {
									t.Fatalf("context[%d] failed to serialize proto TraceContext: %v", i, err)
								}
								jsonBytes, err := serializeTraceContext(jsonCtxs[i])
								if err != nil {
									t.Fatalf("context[%d] failed to serialize JSON TraceContext: %v", i, err)
								}
								if !bytes.Equal(protoBytes, jsonBytes) {
									t.Fatalf("context[%d] mutated TraceContext mismatch between proto and JSON policies", i)
								}
							}
						}
					}
				}
			}
		}

		var rawMap map[string]any
		if err := json.Unmarshal(data, &rawMap); err == nil && rawMap != nil {
			rawMap["type"] = PolicyType
			ps, err := googlepolicy.MakePolicySet("fuzz-rev", []map[string]any{rawMap})
			if err == nil {
				if len(ps.Policies) != 1 {
					t.Fatalf("expected 1 compiled policy, got %d", len(ps.Policies))
				}
				for _, entry := range ps.Policies {
					verifyCompiledTraceTransformPolicy(t, entry.PolicyObj, newContexts())
				}
			}
		}
	})
}
