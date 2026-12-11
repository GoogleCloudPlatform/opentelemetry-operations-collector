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

package policyv1_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
)

func TestTraceTransformPolicy_Serialization(t *testing.T) {
	policy := &policyv1.TraceTransformPolicy{
		Id: "normalize-and-scrub-spans",
		Matchers: []*policyv1.TraceMatcher{
			{
				Target: &policyv1.TraceFieldSelector{
					Target: &policyv1.TraceFieldSelector_RecordField{
						RecordField: policyv1.SpanRecordField_SPAN_RECORD_FIELD_KIND,
					},
				},
				Predicate: &policyv1.Predicate{
					Kind: &policyv1.Predicate_Equality{
						Equality: &policyv1.Value{
							Kind: &policyv1.Value_StringValue{
								StringValue: "SERVER",
							},
						},
					},
				},
			},
		},
		Renamings: []*policyv1.TraceRenaming{
			{
				Source: &policyv1.TraceAttributeSelector{
					Target: &policyv1.TraceAttributeSelector_SpanAttributePath{
						SpanAttributePath: &policyv1.AttributePath{
							Segments: []string{"http.method"},
						},
					},
				},
				Target: &policyv1.TraceAttributeSelector{
					Target: &policyv1.TraceAttributeSelector_SpanAttributePath{
						SpanAttributePath: &policyv1.AttributePath{
							Segments: []string{"http.request.method"},
						},
					},
				},
				UpsertEnabled: proto.Bool(false),
			},
		},
		Additions: []*policyv1.TraceAddition{
			{
				Target: &policyv1.TraceTargetSelector{
					Target: &policyv1.TraceTargetSelector_SpanAttributePath{
						SpanAttributePath: &policyv1.AttributePath{
							Segments: []string{"routing.tier"},
						},
					},
				},
				Source: &policyv1.TraceAddition_Value{
					Value: &policyv1.Value{
						Kind: &policyv1.Value_StringValue{
							StringValue: "critical",
						},
					},
				},
				UpsertEnabled: proto.Bool(true),
			},
			{
				Target: &policyv1.TraceTargetSelector{
					Target: &policyv1.TraceTargetSelector_SpanAttributePath{
						SpanAttributePath: &policyv1.AttributePath{
							Segments: []string{"http.request.method"},
						},
					},
				},
				Source: &policyv1.TraceAddition_Value{
					Value: &policyv1.Value{
						Kind: &policyv1.Value_StringValue{
							StringValue: "UNKNOWN",
						},
					},
				},
				UpsertEnabled: proto.Bool(false),
			},
		},
		Removals: []*policyv1.TraceRemoval{
			{
				Target: &policyv1.TraceAttributeSelector{
					Target: &policyv1.TraceAttributeSelector_SpanAttributePath{
						SpanAttributePath: &policyv1.AttributePath{
							Segments: []string{"debug.raw_headers"},
						},
					},
				},
			},
		},
		Redactions: []*policyv1.TraceRedaction{
			{
				Target: &policyv1.TraceTargetSelector{
					Target: &policyv1.TraceTargetSelector_SpanAttributePath{
						SpanAttributePath: &policyv1.AttributePath{
							Segments: []string{"http.url"},
						},
					},
				},
				Pattern: &policyv1.TraceRedaction_Regex{
					Regex: `\?.*$`,
				},
				Mask: &policyv1.TraceRedaction_Replacement{
					Replacement: "?[REDACTED]",
				},
			},
		},
	}

	// Verify Any packaging.
	anyPolicy, err := anypb.New(policy)
	require.NoError(t, err)
	assert.Equal(t, "type.googleapis.com/google.telemetry.policy.v1.TraceTransformPolicy", anyPolicy.GetTypeUrl())

	// Round-trip binary serialization.
	data, err := proto.Marshal(policy)
	require.NoError(t, err)

	unmarshaled := &policyv1.TraceTransformPolicy{}
	require.NoError(t, proto.Unmarshal(data, unmarshaled))

	assert.True(t, proto.Equal(policy, unmarshaled))
	assert.Equal(t, "normalize-and-scrub-spans", unmarshaled.GetId())
	require.Len(t, unmarshaled.GetMatchers(), 1)
	require.Len(t, unmarshaled.GetRenamings(), 1)
	require.Len(t, unmarshaled.GetAdditions(), 2)
	require.Len(t, unmarshaled.GetRemovals(), 1)
	require.Len(t, unmarshaled.GetRedactions(), 1)
	require.NotNil(t, unmarshaled.GetAdditions()[0].UpsertEnabled)
	assert.True(t, unmarshaled.GetAdditions()[0].GetUpsertEnabled())
	require.NotNil(t, unmarshaled.GetAdditions()[1].UpsertEnabled)
	assert.False(t, unmarshaled.GetAdditions()[1].GetUpsertEnabled())
}

func TestTraceTransformPolicy_JSONSerialization(t *testing.T) {
	policy := &policyv1.TraceTransformPolicy{
		Id: "redact-db-statement",
		Matchers: []*policyv1.TraceMatcher{
			{
				Target: &policyv1.TraceFieldSelector{
					Target: &policyv1.TraceFieldSelector_ResourceAttributePath{
						ResourceAttributePath: &policyv1.AttributePath{
							Segments: []string{"service.name"},
						},
					},
				},
				Predicate: &policyv1.Predicate{
					Kind: &policyv1.Predicate_Equality{
						Equality: &policyv1.Value{
							Kind: &policyv1.Value_StringValue{
								StringValue: "payments-api",
							},
						},
					},
				},
			},
			{
				Target: &policyv1.TraceFieldSelector{
					Target: &policyv1.TraceFieldSelector_SpanAttributePath{
						SpanAttributePath: &policyv1.AttributePath{
							Segments: []string{"db.system"},
						},
					},
				},
				Predicate: &policyv1.Predicate{
					Kind: &policyv1.Predicate_Glob{
						Glob: "postgres*",
					},
				},
			},
		},
		Redactions: []*policyv1.TraceRedaction{
			{
				Target: &policyv1.TraceTargetSelector{
					Target: &policyv1.TraceTargetSelector_SpanAttributePath{
						SpanAttributePath: &policyv1.AttributePath{
							Segments: []string{"db.statement"},
						},
					},
				},
				Pattern: &policyv1.TraceRedaction_Regex{
					Regex: `'[^']*'`,
				},
				Mask: &policyv1.TraceRedaction_Replacement{
					Replacement: "'[REDACTED]'",
				},
			},
		},
	}

	jsonData, err := protojson.Marshal(policy)
	require.NoError(t, err)

	unmarshaled := &policyv1.TraceTransformPolicy{}
	require.NoError(t, protojson.Unmarshal(jsonData, unmarshaled))
	assert.True(t, proto.Equal(policy, unmarshaled))
}

func TestTraceTransformPolicy_AllStageListsAndUnconditionalMatchers(t *testing.T) {
	variants := []*policyv1.TraceTransformPolicy{
		{
			// Unconditional removal operation (empty matchers).
			Id: "remove-internal-debug-attr",
			Removals: []*policyv1.TraceRemoval{
				{
					Target: &policyv1.TraceAttributeSelector{
						Target: &policyv1.TraceAttributeSelector_SpanAttributePath{
							SpanAttributePath: &policyv1.AttributePath{Segments: []string{"debug.trace_dump"}},
						},
					},
				},
			},
		},
		{
			// Renaming operation across nested span attributes.
			Id: "rename-legacy-user-id",
			Renamings: []*policyv1.TraceRenaming{
				{
					Source: &policyv1.TraceAttributeSelector{
						Target: &policyv1.TraceAttributeSelector_SpanAttributePath{
							SpanAttributePath: &policyv1.AttributePath{Segments: []string{"legacy", "userId"}},
						},
					},
					Target: &policyv1.TraceAttributeSelector{
						Target: &policyv1.TraceAttributeSelector_SpanAttributePath{
							SpanAttributePath: &policyv1.AttributePath{Segments: []string{"user", "id"}},
						},
					},
					UpsertEnabled: proto.Bool(false),
				},
			},
		},
		{
			// Unconditional redaction on span name.
			Id: "redact-span-name-ids",
			Redactions: []*policyv1.TraceRedaction{
				{
					Target: &policyv1.TraceTargetSelector{
						Target: &policyv1.TraceTargetSelector_RecordField{
							RecordField: policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME,
						},
					},
					Pattern: &policyv1.TraceRedaction_Regex{
						Regex: `/users/\d+`,
					},
					Mask: &policyv1.TraceRedaction_Replacement{
						Replacement: "/users/[REDACTED]",
					},
				},
			},
		},
	}

	for _, p := range variants {
		t.Run(p.GetId(), func(t *testing.T) {
			data, err := proto.Marshal(p)
			require.NoError(t, err)
			out := &policyv1.TraceTransformPolicy{}
			require.NoError(t, proto.Unmarshal(data, out))
			assert.True(t, proto.Equal(p, out))

			jsonData, err := protojson.Marshal(p)
			require.NoError(t, err)
			jsonOut := &policyv1.TraceTransformPolicy{}
			require.NoError(t, protojson.Unmarshal(jsonData, jsonOut))
			assert.True(t, proto.Equal(p, jsonOut))
		})
	}
}

func TestTraceTransformPolicy_OptionalAndOneofFieldsPresence(t *testing.T) {
	// 1. Omitted pattern/mask oneof fields remain nil while getters return default zero values.
	omittedJSON := []byte(`{
		"id": "redact-entire-attribute",
		"redactions": [
			{
				"target": {
					"spanAttributePath": {"segments": ["auth.token"]}
				}
			}
		]
	}`)
	omittedPolicy := &policyv1.TraceTransformPolicy{}
	require.NoError(t, protojson.Unmarshal(omittedJSON, omittedPolicy))
	require.Len(t, omittedPolicy.GetRedactions(), 1)
	assert.Nil(t, omittedPolicy.GetRedactions()[0].GetPattern())
	assert.Equal(t, "", omittedPolicy.GetRedactions()[0].GetRegex())
	assert.Nil(t, omittedPolicy.GetRedactions()[0].GetMask())
	assert.Equal(t, "", omittedPolicy.GetRedactions()[0].GetReplacement())

	// 2. Explicit zero values (upsertEnabled: false, regex: "", replacement: "") preserve presence.
	explicitZeroJSON := []byte(`{
		"id": "add-and-redact-explicit-zero",
		"additions": [
			{
				"target": {"spanAttributePath": {"segments": ["tier"]}},
				"value": {"stringValue": "default"},
				"upsertEnabled": false
			}
		],
		"redactions": [
			{
				"target": {"spanAttributePath": {"segments": ["secret"]}},
				"regex": "",
				"replacement": ""
			}
		]
	}`)
	explicitZeroPolicy := &policyv1.TraceTransformPolicy{}
	require.NoError(t, protojson.Unmarshal(explicitZeroJSON, explicitZeroPolicy))
	require.Len(t, explicitZeroPolicy.GetAdditions(), 1)
	require.NotNil(t, explicitZeroPolicy.GetAdditions()[0].UpsertEnabled)
	assert.False(t, explicitZeroPolicy.GetAdditions()[0].GetUpsertEnabled())
	require.Len(t, explicitZeroPolicy.GetRedactions(), 1)
	require.IsType(t, &policyv1.TraceRedaction_Regex{}, explicitZeroPolicy.GetRedactions()[0].GetPattern())
	require.IsType(t, &policyv1.TraceRedaction_Replacement{}, explicitZeroPolicy.GetRedactions()[0].GetMask())
}

func TestTraceTransformPolicy_RecordFieldAndNestedPathTargets(t *testing.T) {
	policies := []*policyv1.TraceTransformPolicy{
		{
			Id: "add-span-name-fallback",
			Additions: []*policyv1.TraceAddition{
				{
					Target: &policyv1.TraceTargetSelector{
						Target: &policyv1.TraceTargetSelector_RecordField{
							RecordField: policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME,
						},
					},
					Source: &policyv1.TraceAddition_Value{
						Value: &policyv1.Value{
							Kind: &policyv1.Value_StringValue{StringValue: "unnamed-span"},
						},
					},
					UpsertEnabled: proto.Bool(false),
				},
			},
		},
		{
			Id: "add-nested-span-attr-upsert",
			Additions: []*policyv1.TraceAddition{
				{
					Target: &policyv1.TraceTargetSelector{
						Target: &policyv1.TraceTargetSelector_SpanAttributePath{
							SpanAttributePath: &policyv1.AttributePath{
								Segments: []string{"gcp", "utr", "classification"},
							},
						},
					},
					Source: &policyv1.TraceAddition_Value{
						Value: &policyv1.Value{
							Kind: &policyv1.Value_StringValue{StringValue: "restricted"},
						},
					},
					UpsertEnabled: proto.Bool(true),
				},
			},
		},
		{
			Id: "redact-span-name-whole",
			Redactions: []*policyv1.TraceRedaction{
				{
					Target: &policyv1.TraceTargetSelector{
						Target: &policyv1.TraceTargetSelector_RecordField{
							RecordField: policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME,
						},
					},
					Mask: &policyv1.TraceRedaction_Replacement{
						Replacement: "REDACTED_SPAN",
					},
				},
			},
		},
	}

	for _, p := range policies {
		t.Run(p.GetId(), func(t *testing.T) {
			data, err := proto.Marshal(p)
			require.NoError(t, err)
			out := &policyv1.TraceTransformPolicy{}
			require.NoError(t, proto.Unmarshal(data, out))
			assert.True(t, proto.Equal(p, out))

			jsonData, err := protojson.Marshal(p)
			require.NoError(t, err)
			jsonOut := &policyv1.TraceTransformPolicy{}
			require.NoError(t, protojson.Unmarshal(jsonData, jsonOut))
			assert.True(t, proto.Equal(p, jsonOut))
		})
	}
}
