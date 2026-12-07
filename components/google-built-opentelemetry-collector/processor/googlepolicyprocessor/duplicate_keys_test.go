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
	"testing"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"google.golang.org/protobuf/proto"
)

func strEqPredicate(s string) *policyv1.Predicate {
	return &policyv1.Predicate{
		Kind: &policyv1.Predicate_Equality{
			Equality: &policyv1.Value{
				Kind: &policyv1.Value_StringValue{StringValue: s},
			},
		},
	}
}

func TestTransformLogs_DuplicateOTLPKeys(t *testing.T) {
	policies := []googlepolicy.TransformationPolicy{
		mustPolicy(t, &policyv1.LogFilterPolicy{
			Id:     "drop-dup-log-attr",
			Action: policyv1.Action_ACTION_DROP.Enum(),
			Matchers: []*policyv1.LogMatcher{{
				Target: &policyv1.LogFieldSelector{
					Target: &policyv1.LogFieldSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"dup_filter"}},
					},
				},
				Predicate: strEqPredicate("drop_val"),
			}},
		}),
		mustPolicy(t, &policyv1.LogFilterPolicy{
			Id:     "drop-dup-res-attr",
			Action: policyv1.Action_ACTION_DROP.Enum(),
			Matchers: []*policyv1.LogMatcher{{
				Target: &policyv1.LogFieldSelector{
					Target: &policyv1.LogFieldSelector_ResourceAttributePath{
						ResourceAttributePath: &policyv1.AttributePath{Segments: []string{"dup_res"}},
					},
				},
				Predicate: strEqPredicate("drop_val"),
			}},
		}),
		mustPolicy(t, &policyv1.LogFilterPolicy{
			Id:     "drop-dup-scope-attr",
			Action: policyv1.Action_ACTION_DROP.Enum(),
			Matchers: []*policyv1.LogMatcher{{
				Target: &policyv1.LogFieldSelector{
					Target: &policyv1.LogFieldSelector_ScopeAttributePath{
						ScopeAttributePath: &policyv1.AttributePath{Segments: []string{"dup_scope"}},
					},
				},
				Predicate: strEqPredicate("drop_val"),
			}},
		}),
		mustPolicy(t, &policyv1.LogTransformPolicy{
			Id: "transform-dups",
			Renamings: []*policyv1.LogRenaming{{
				Source: &policyv1.LogAttributeSelector{
					Target: &policyv1.LogAttributeSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"dup_rename_src"}},
					},
				},
				Target: &policyv1.LogAttributeSelector{
					Target: &policyv1.LogAttributeSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"dup_rename_dst"}},
					},
				},
				UpsertEnabled: proto.Bool(true),
			}},
			Additions: []*policyv1.LogAddition{
				{
					Target: &policyv1.LogTargetSelector{
						Target: &policyv1.LogTargetSelector_LogAttributePath{
							LogAttributePath: &policyv1.AttributePath{Segments: []string{"dup_upsert"}},
						},
					},
					Source: &policyv1.LogAddition_Value{
						Value: &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: "UPSERTED"}},
					},
					UpsertEnabled: proto.Bool(true),
				},
				{
					Target: &policyv1.LogTargetSelector{
						Target: &policyv1.LogTargetSelector_LogAttributePath{
							LogAttributePath: &policyv1.AttributePath{Segments: []string{"dup_add_noups"}},
						},
					},
					Source: &policyv1.LogAddition_Value{
						Value: &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: "IGNORED"}},
					},
					UpsertEnabled: proto.Bool(false),
				},
			},
			Removals: []*policyv1.LogRemoval{{
				Target: &policyv1.LogAttributeSelector{
					Target: &policyv1.LogAttributeSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"dup_parent", "secret"}},
					},
				},
			}},
			Redactions: []*policyv1.LogRedaction{
				{
					Target: &policyv1.LogTargetSelector{
						Target: &policyv1.LogTargetSelector_LogAttributePath{
							LogAttributePath: &policyv1.AttributePath{Segments: []string{"dup_secret"}},
						},
					},
				},
				{
					Target: &policyv1.LogTargetSelector{
						Target: &policyv1.LogTargetSelector_BodyFieldPath{
							BodyFieldPath: &policyv1.AttributePath{Segments: []string{"dup_body_sec"}},
						},
					},
				},
			},
		}),
	}

	ev, err := NewEvaluator(policies)
	require.NoError(t, err)

	rawJSON := []byte(`{
		"resourceLogs": [
			{
				"resource": {
					"attributes": [
						{"key": "dup_res", "value": {"stringValue": "drop_val"}},
						{"key": "dup_res", "value": {"stringValue": "safe_val"}}
					]
				},
				"scopeLogs": [
					{
						"scope": {
							"attributes": [
								{"key": "dup_scope", "value": {"stringValue": "drop_val"}},
								{"key": "dup_scope", "value": {"stringValue": "safe_val"}}
							]
						},
						"logRecords": [
							{
								"attributes": [
									{"key": "case", "value": {"stringValue": "log_safe_then_drop"}},
									{"key": "dup_filter", "value": {"stringValue": "safe_val"}},
									{"key": "dup_filter", "value": {"stringValue": "drop_val"}}
								]
							},
							{
								"body": {
									"kvlistValue": {
										"values": [
											{"key": "dup_body_sec", "value": {"stringValue": "BODY_SECRET_1"}},
											{"key": "dup_body_sec", "value": {"stringValue": "BODY_SECRET_2"}}
										]
									}
								},
								"attributes": [
									{"key": "case", "value": {"stringValue": "log_drop_then_safe_and_transforms"}},
									{"key": "dup_filter", "value": {"stringValue": "drop_val"}},
									{"key": "dup_filter", "value": {"stringValue": "safe_val"}},
									{"key": "dup_secret", "value": {"stringValue": "FIRST_SECRET"}},
									{"key": "dup_secret", "value": {"stringValue": "SECOND_SECRET"}},
									{"key": "dup_upsert", "value": {"stringValue": "A"}},
									{"key": "dup_upsert", "value": {"stringValue": "B"}},
									{"key": "dup_add_noups", "value": {"stringValue": "A"}},
									{"key": "dup_add_noups", "value": {"stringValue": "B"}},
									{"key": "dup_rename_src", "value": {"stringValue": "REN_1"}},
									{"key": "dup_rename_src", "value": {"stringValue": "REN_2"}},
									{"key": "dup_parent", "value": {"kvlistValue": {"values": [
										{"key": "secret", "value": {"stringValue": "P1_SEC"}}
									]}}},
									{"key": "dup_parent", "value": {"kvlistValue": {"values": [
										{"key": "secret", "value": {"stringValue": "P2_SEC"}}
									]}}}
								]
							}
						]
					},
					{
						"scope": {
							"attributes": [
								{"key": "dup_scope", "value": {"stringValue": "safe_val"}},
								{"key": "dup_scope", "value": {"stringValue": "drop_val"}}
							]
						},
						"logRecords": [
							{
								"attributes": [
									{"key": "case", "value": {"stringValue": "scope_safe_then_drop"}}
								]
							}
						]
					}
				]
			},
			{
				"resource": {
					"attributes": [
						{"key": "dup_res", "value": {"stringValue": "safe_val"}},
						{"key": "dup_res", "value": {"stringValue": "drop_val"}}
					]
				},
				"scopeLogs": [{
					"logRecords": [{
						"attributes": [
							{"key": "case", "value": {"stringValue": "res_safe_then_drop"}}
						]
					}]
				}]
			}
		]
	}`)

	var u plog.JSONUnmarshaler
	ld, err := u.UnmarshalLogs(rawJSON)
	require.NoError(t, err)

	ev.TransformLogs(ld)

	// Only the single [drop_val, safe_val] record should survive.
	require.Equal(t, 1, ld.ResourceLogs().Len())
	rl := ld.ResourceLogs().At(0)
	assertNoDuplicateKeysInMap(t, rl.Resource().Attributes())
	resVal, ok := rl.Resource().Attributes().Get("dup_res")
	require.True(t, ok)
	assert.Equal(t, "safe_val", resVal.Str())

	require.Equal(t, 1, rl.ScopeLogs().Len())
	sl := rl.ScopeLogs().At(0)
	assertNoDuplicateKeysInMap(t, sl.Scope().Attributes())
	scopeVal, ok := sl.Scope().Attributes().Get("dup_scope")
	require.True(t, ok)
	assert.Equal(t, "safe_val", scopeVal.Str())

	require.Equal(t, 1, sl.LogRecords().Len())
	lr := sl.LogRecords().At(0)
	assertNoDuplicateKeysInMap(t, lr.Attributes())
	assertNoDuplicateKeysInValue(t, lr.Body())

	getAttr := func(k string) string {
		v, found := lr.Attributes().Get(k)
		require.True(t, found, "missing attribute %q", k)
		return v.Str()
	}
	assert.Equal(t, "log_drop_then_safe_and_transforms", getAttr("case"))
	assert.Equal(t, "safe_val", getAttr("dup_filter"))
	assert.Equal(t, "[REDACTED]", getAttr("dup_secret"))
	assert.Equal(t, "UPSERTED", getAttr("dup_upsert"))
	assert.Equal(t, "B", getAttr("dup_add_noups"))
	assert.Equal(t, "REN_2", getAttr("dup_rename_dst"))
	_, hasSrc := lr.Attributes().Get("dup_rename_src")
	assert.False(t, hasSrc)

	dupParent, ok := lr.Attributes().Get("dup_parent")
	require.True(t, ok)
	assert.Equal(t, 0, dupParent.Map().Len())

	bodyMap := lr.Body().Map()
	assert.Equal(t, 1, bodyMap.Len())
	bodySec, ok := bodyMap.Get("dup_body_sec")
	require.True(t, ok)
	assert.Equal(t, "[REDACTED]", bodySec.Str())
}

func TestTransformMetrics_DuplicateOTLPKeys(t *testing.T) {
	policies := []googlepolicy.TransformationPolicy{
		mustPolicy(t, &policyv1.MetricFilterPolicy{
			Id:     "drop-dup-dp",
			Action: policyv1.Action_ACTION_DROP.Enum(),
			Matchers: []*policyv1.MetricMatcher{{
				Target: &policyv1.MetricFieldSelector{
					Target: &policyv1.MetricFieldSelector_DataPointAttributePath{
						DataPointAttributePath: &policyv1.AttributePath{Segments: []string{"dup_dp"}},
					},
				},
				Predicate: strEqPredicate("drop_val"),
			}},
		}),
		mustPolicy(t, &policyv1.MetricFilterPolicy{
			Id:     "drop-dup-kv",
			Action: policyv1.Action_ACTION_DROP.Enum(),
			Matchers: []*policyv1.MetricMatcher{{
				Target: &policyv1.MetricFieldSelector{
					Target: &policyv1.MetricFieldSelector_DataPointAttributePath{
						DataPointAttributePath: &policyv1.AttributePath{Segments: []string{"dup_kv", "inner"}},
					},
				},
				Predicate: strEqPredicate("drop_val"),
			}},
		}),
		mustPolicy(t, &policyv1.MetricFilterPolicy{
			Id:     "drop-dup-scope",
			Action: policyv1.Action_ACTION_DROP.Enum(),
			Matchers: []*policyv1.MetricMatcher{{
				Target: &policyv1.MetricFieldSelector{
					Target: &policyv1.MetricFieldSelector_ScopeAttributePath{
						ScopeAttributePath: &policyv1.AttributePath{Segments: []string{"dup_scope"}},
					},
				},
				Predicate: strEqPredicate("drop_val"),
			}},
		}),
		mustPolicy(t, &policyv1.MetricFilterPolicy{
			Id:     "drop-evil-service",
			Action: policyv1.Action_ACTION_DROP.Enum(),
			Matchers: []*policyv1.MetricMatcher{{
				Target: &policyv1.MetricFieldSelector{
					Target: &policyv1.MetricFieldSelector_ResourceAttributePath{
						ResourceAttributePath: &policyv1.AttributePath{Segments: []string{"service.name"}},
					},
				},
				Predicate: strEqPredicate("evil-svc"),
			}},
		}),
		// Catch-all drop for m_keep_test paired with ACTION_KEEP on dup_keep == "trusted".
		mustPolicy(t, &policyv1.MetricFilterPolicy{
			Id:     "drop-keep-test-catchall",
			Action: policyv1.Action_ACTION_DROP.Enum(),
			Matchers: []*policyv1.MetricMatcher{{
				Target: &policyv1.MetricFieldSelector{
					Target: &policyv1.MetricFieldSelector_DescriptorField{
						DescriptorField: policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_NAME,
					},
				},
				Predicate: strEqPredicate("m_keep_test"),
			}},
		}),
		mustPolicy(t, &policyv1.MetricFilterPolicy{
			Id:     "keep-trusted-dp",
			Action: policyv1.Action_ACTION_KEEP.Enum(),
			Matchers: []*policyv1.MetricMatcher{{
				Target: &policyv1.MetricFieldSelector{
					Target: &policyv1.MetricFieldSelector_DataPointAttributePath{
						DataPointAttributePath: &policyv1.AttributePath{Segments: []string{"dup_keep"}},
					},
				},
				Predicate: strEqPredicate("trusted"),
			}},
		}),
	}

	ev, err := NewEvaluator(policies)
	require.NoError(t, err)

	rawJSON := []byte(`{
		"resourceMetrics": [
			{
				"resource": {
					"attributes": [
						{"key": "service.name", "value": {"stringValue": "safe-svc"}},
						{"key": "service.name", "value": {"stringValue": "evil-svc"}}
					]
				},
				"scopeMetrics": [{
					"metrics": [{
						"name": "m_res_evil",
						"gauge": {"dataPoints": [{"asDouble": 1.0}]}
					}]
				}]
			},
			{
				"resource": {
					"attributes": [
						{"key": "service.name", "value": {"stringValue": "evil-svc"}},
						{"key": "service.name", "value": {"stringValue": "safe-svc"}}
					]
				},
				"scopeMetrics": [
					{
						"scope": {
							"attributes": [
								{"key": "dup_scope", "value": {"stringValue": "safe_val"}},
								{"key": "dup_scope", "value": {"stringValue": "drop_val"}}
							]
						},
						"metrics": [{
							"name": "m_scope_drop",
							"gauge": {"dataPoints": [{"asDouble": 1.0}]}
						}]
					},
					{
						"scope": {
							"attributes": [
								{"key": "dup_scope", "value": {"stringValue": "drop_val"}},
								{"key": "dup_scope", "value": {"stringValue": "safe_val"}}
							]
						},
						"metrics": [
							{
								"name": "m_dup_test",
								"gauge": {
									"dataPoints": [
										{
											"asDouble": 1.0,
											"attributes": [
												{"key": "case", "value": {"stringValue": "dp_safe_then_drop"}},
												{"key": "dup_dp", "value": {"stringValue": "safe_val"}},
												{"key": "dup_dp", "value": {"stringValue": "drop_val"}}
											]
										},
										{
											"asDouble": 2.0,
											"attributes": [
												{"key": "case", "value": {"stringValue": "kv_safe_then_drop"}},
												{"key": "dup_kv", "value": {"kvlistValue": {"values": [
													{"key": "inner", "value": {"stringValue": "safe_val"}},
													{"key": "inner", "value": {"stringValue": "drop_val"}}
												]}}}
											]
										},
										{
											"asDouble": 3.0,
											"attributes": [
												{"key": "case", "value": {"stringValue": "dp_and_kv_drop_then_safe"}},
												{"key": "dup_dp", "value": {"stringValue": "drop_val"}},
												{"key": "dup_dp", "value": {"stringValue": "safe_val"}},
												{"key": "dup_kv", "value": {"kvlistValue": {"values": [
													{"key": "inner", "value": {"stringValue": "drop_val"}},
													{"key": "inner", "value": {"stringValue": "safe_val"}}
												]}}}
											]
										}
									]
								}
							},
							{
								"name": "m_keep_test",
								"gauge": {
									"dataPoints": [
										{
											"asDouble": 1.0,
											"attributes": [
												{"key": "case", "value": {"stringValue": "trusted_then_untrusted"}},
												{"key": "dup_keep", "value": {"stringValue": "trusted"}},
												{"key": "dup_keep", "value": {"stringValue": "untrusted"}}
											]
										},
										{
											"asDouble": 2.0,
											"attributes": [
												{"key": "case", "value": {"stringValue": "untrusted_then_trusted"}},
												{"key": "dup_keep", "value": {"stringValue": "untrusted"}},
												{"key": "dup_keep", "value": {"stringValue": "trusted"}}
											]
										}
									]
								}
							}
						]
					}
				]
			}
		]
	}`)

	var u pmetric.JSONUnmarshaler
	md, err := u.UnmarshalMetrics(rawJSON)
	require.NoError(t, err)

	ev.TransformMetrics(md)

	require.Equal(t, 1, md.ResourceMetrics().Len())
	rm := md.ResourceMetrics().At(0)
	assertNoDuplicateKeysInMap(t, rm.Resource().Attributes())
	svc, ok := rm.Resource().Attributes().Get("service.name")
	require.True(t, ok)
	assert.Equal(t, "safe-svc", svc.Str())

	require.Equal(t, 1, rm.ScopeMetrics().Len())
	sm := rm.ScopeMetrics().At(0)
	assertNoDuplicateKeysInMap(t, sm.Scope().Attributes())
	scopeVal, ok := sm.Scope().Attributes().Get("dup_scope")
	require.True(t, ok)
	assert.Equal(t, "safe_val", scopeVal.Str())

	require.Equal(t, 2, sm.Metrics().Len())

	mDup := sm.Metrics().At(0)
	assert.Equal(t, "m_dup_test", mDup.Name())
	require.Equal(t, 1, mDup.Gauge().DataPoints().Len())
	dpDup := mDup.Gauge().DataPoints().At(0)
	assertNoDuplicateKeysInMap(t, dpDup.Attributes())
	caseVal, _ := dpDup.Attributes().Get("case")
	assert.Equal(t, "dp_and_kv_drop_then_safe", caseVal.Str())
	dpAttr, _ := dpDup.Attributes().Get("dup_dp")
	assert.Equal(t, "safe_val", dpAttr.Str())
	kvAttr, _ := dpDup.Attributes().Get("dup_kv")
	assert.Equal(t, 1, kvAttr.Map().Len())
	innerVal, _ := kvAttr.Map().Get("inner")
	assert.Equal(t, "safe_val", innerVal.Str())

	mKeep := sm.Metrics().At(1)
	assert.Equal(t, "m_keep_test", mKeep.Name())
	require.Equal(t, 1, mKeep.Gauge().DataPoints().Len())
	dpKeep := mKeep.Gauge().DataPoints().At(0)
	assertNoDuplicateKeysInMap(t, dpKeep.Attributes())
	keepCase, _ := dpKeep.Attributes().Get("case")
	assert.Equal(t, "untrusted_then_trusted", keepCase.Str())
	keepVal, _ := dpKeep.Attributes().Get("dup_keep")
	assert.Equal(t, "trusted", keepVal.Str())
}

func TestTransformMetrics_DuplicateOTLPKeys_InstrumentKeepAndAllMetricTypes(t *testing.T) {
	t.Run("instrument-level ACTION_KEEP on duplicate resource and scope attributes", func(t *testing.T) {
		policies := []googlepolicy.TransformationPolicy{
			mustPolicy(t, &policyv1.MetricFilterPolicy{
				Id:     "drop-all-target",
				Action: policyv1.Action_ACTION_DROP.Enum(),
				Matchers: []*policyv1.MetricMatcher{{
					Target: &policyv1.MetricFieldSelector{
						Target: &policyv1.MetricFieldSelector_DescriptorField{
							DescriptorField: policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_NAME,
						},
					},
					Predicate: strEqPredicate("m_inst_keep"),
				}},
			}),
			mustPolicy(t, &policyv1.MetricFilterPolicy{
				Id:     "keep-trusted-res-and-scope",
				Action: policyv1.Action_ACTION_KEEP.Enum(),
				Matchers: []*policyv1.MetricMatcher{
					{
						Target: &policyv1.MetricFieldSelector{
							Target: &policyv1.MetricFieldSelector_ResourceAttributePath{
								ResourceAttributePath: &policyv1.AttributePath{Segments: []string{"service.name"}},
							},
						},
						Predicate: strEqPredicate("trusted-svc"),
					},
					{
						Target: &policyv1.MetricFieldSelector{
							Target: &policyv1.MetricFieldSelector_ScopeAttributePath{
								ScopeAttributePath: &policyv1.AttributePath{Segments: []string{"tier"}},
							},
						},
						Predicate: strEqPredicate("gold"),
					},
				},
			}),
		}

		ev, err := NewEvaluator(policies)
		require.NoError(t, err)

		rawJSON := []byte(`{
			"resourceMetrics": [
				{
					"resource": {"attributes": [
						{"key": "service.name", "value": {"stringValue": "trusted-svc"}},
						{"key": "service.name", "value": {"stringValue": "untrusted-svc"}}
					]},
					"scopeMetrics": [{
						"scope": {"attributes": [{"key": "tier", "value": {"stringValue": "gold"}}]},
						"metrics": [{"name": "m_inst_keep", "gauge": {"dataPoints": [{"asDouble": 1.0}]}}]
					}]
				},
				{
					"resource": {"attributes": [
						{"key": "service.name", "value": {"stringValue": "untrusted-svc"}},
						{"key": "service.name", "value": {"stringValue": "trusted-svc"}}
					]},
					"scopeMetrics": [
						{
							"scope": {"attributes": [
								{"key": "tier", "value": {"stringValue": "gold"}},
								{"key": "tier", "value": {"stringValue": "bronze"}}
							]},
							"metrics": [{"name": "m_inst_keep", "gauge": {"dataPoints": [{"asDouble": 2.0}]}}]
						},
						{
							"scope": {"attributes": [
								{"key": "tier", "value": {"stringValue": "bronze"}},
								{"key": "tier", "value": {"stringValue": "gold"}}
							]},
							"metrics": [{"name": "m_inst_keep", "gauge": {"dataPoints": [{"asDouble": 3.0}]}}]
						}
					]
				}
			]
		}`)

		var u pmetric.JSONUnmarshaler
		md, err := u.UnmarshalMetrics(rawJSON)
		require.NoError(t, err)
		ev.TransformMetrics(md)

		require.Equal(t, 1, md.ResourceMetrics().Len())
		rm := md.ResourceMetrics().At(0)
		assertNoDuplicateKeysInMap(t, rm.Resource().Attributes())
		svc, _ := rm.Resource().Attributes().Get("service.name")
		assert.Equal(t, "trusted-svc", svc.Str())

		require.Equal(t, 1, rm.ScopeMetrics().Len())
		sm := rm.ScopeMetrics().At(0)
		assertNoDuplicateKeysInMap(t, sm.Scope().Attributes())
		tier, _ := sm.Scope().Attributes().Get("tier")
		assert.Equal(t, "gold", tier.Str())
		require.Equal(t, 1, sm.Metrics().Len())
		assert.Equal(t, 3.0, sm.Metrics().At(0).Gauge().DataPoints().At(0).DoubleValue())
	})

	t.Run("datapoint deduplication across Sum, Histogram, ExponentialHistogram, and Summary", func(t *testing.T) {
		ev, err := NewEvaluator([]googlepolicy.TransformationPolicy{
			mustPolicy(t, &policyv1.MetricFilterPolicy{
				Id:     "drop-dup-dp",
				Action: policyv1.Action_ACTION_DROP.Enum(),
				Matchers: []*policyv1.MetricMatcher{{
					Target: &policyv1.MetricFieldSelector{
						Target: &policyv1.MetricFieldSelector_DataPointAttributePath{
							DataPointAttributePath: &policyv1.AttributePath{Segments: []string{"dup_dp"}},
						},
					},
					Predicate: strEqPredicate("drop_val"),
				}},
			}),
		})
		require.NoError(t, err)

		dpPair := `[
			{"attributes": [{"key": "dup_dp", "value": {"stringValue": "safe_val"}}, {"key": "dup_dp", "value": {"stringValue": "drop_val"}}]},
			{"attributes": [{"key": "dup_dp", "value": {"stringValue": "drop_val"}}, {"key": "dup_dp", "value": {"stringValue": "safe_val"}}]}
		]`
		rawJSON := []byte(`{"resourceMetrics":[{"scopeMetrics":[{"metrics":[
			{"name": "m_sum", "sum": {"dataPoints": ` + dpPair + `}},
			{"name": "m_hist", "histogram": {"dataPoints": ` + dpPair + `}},
			{"name": "m_exphist", "exponentialHistogram": {"dataPoints": ` + dpPair + `}},
			{"name": "m_summary", "summary": {"dataPoints": ` + dpPair + `}}
		]}]}]}`)

		var u pmetric.JSONUnmarshaler
		md, err := u.UnmarshalMetrics(rawJSON)
		require.NoError(t, err)
		ev.TransformMetrics(md)

		metrics := md.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics()
		require.Equal(t, 4, metrics.Len())

		checkSingleSafe := func(attrs pcommon.Map) {
			t.Helper()
			assertNoDuplicateKeysInMap(t, attrs)
			assert.Equal(t, 1, attrs.Len())
			v, ok := attrs.Get("dup_dp")
			require.True(t, ok)
			assert.Equal(t, "safe_val", v.Str())
		}

		require.Equal(t, 1, metrics.At(0).Sum().DataPoints().Len())
		checkSingleSafe(metrics.At(0).Sum().DataPoints().At(0).Attributes())

		require.Equal(t, 1, metrics.At(1).Histogram().DataPoints().Len())
		checkSingleSafe(metrics.At(1).Histogram().DataPoints().At(0).Attributes())

		require.Equal(t, 1, metrics.At(2).ExponentialHistogram().DataPoints().Len())
		checkSingleSafe(metrics.At(2).ExponentialHistogram().DataPoints().At(0).Attributes())

		require.Equal(t, 1, metrics.At(3).Summary().DataPoints().Len())
		checkSingleSafe(metrics.At(3).Summary().DataPoints().At(0).Attributes())
	})
}

func TestTransformTraces_DuplicateOTLPKeys(t *testing.T) {
	policies := []googlepolicy.TransformationPolicy{
		mustPolicy(t, &policyv1.TraceFilterPolicy{
			Id: "drop-dup-span",
			Matchers: []*policyv1.TraceMatcher{{
				Target: &policyv1.TraceFieldSelector{
					Target: &policyv1.TraceFieldSelector_SpanAttributePath{
						SpanAttributePath: &policyv1.AttributePath{Segments: []string{"dup_span"}},
					},
				},
				Predicate: strEqPredicate("drop_val"),
			}},
		}),
		mustPolicy(t, &policyv1.TraceFilterPolicy{
			Id: "drop-dup-res",
			Matchers: []*policyv1.TraceMatcher{{
				Target: &policyv1.TraceFieldSelector{
					Target: &policyv1.TraceFieldSelector_ResourceAttributePath{
						ResourceAttributePath: &policyv1.AttributePath{Segments: []string{"dup_res"}},
					},
				},
				Predicate: strEqPredicate("drop_val"),
			}},
		}),
		mustPolicy(t, &policyv1.TraceFilterPolicy{
			Id: "drop-dup-scope",
			Matchers: []*policyv1.TraceMatcher{{
				Target: &policyv1.TraceFieldSelector{
					Target: &policyv1.TraceFieldSelector_ScopeAttributePath{
						ScopeAttributePath: &policyv1.AttributePath{Segments: []string{"dup_scope"}},
					},
				},
				Predicate: strEqPredicate("drop_val"),
			}},
		}),
		// TraceSamplingPolicy sharing CompiledTraceMatcher: sample at 100% only when dup_sample == "sample".
		mustPolicy(t, &policyv1.TraceSamplingPolicy{
			Id:              "sample-dup-match",
			SamplingPercent: 100.0,
			Matchers: []*policyv1.TraceMatcher{{
				Target: &policyv1.TraceFieldSelector{
					Target: &policyv1.TraceFieldSelector_SpanAttributePath{
						SpanAttributePath: &policyv1.AttributePath{Segments: []string{"dup_sample"}},
					},
				},
				Predicate: strEqPredicate("sample"),
			}},
		}),
	}

	ev, err := NewEvaluator(policies)
	require.NoError(t, err)

	rawJSON := []byte(`{
		"resourceSpans": [
			{
				"resource": {
					"attributes": [
						{"key": "dup_res", "value": {"stringValue": "safe_val"}},
						{"key": "dup_res", "value": {"stringValue": "drop_val"}}
					]
				},
				"scopeSpans": [{
					"spans": [{"name": "res_safe_then_drop", "traceId": "0102030405060708090a0b0c0d0e0f10", "spanId": "0102030405060708"}]
				}]
			},
			{
				"resource": {
					"attributes": [
						{"key": "dup_res", "value": {"stringValue": "drop_val"}},
						{"key": "dup_res", "value": {"stringValue": "safe_val"}}
					]
				},
				"scopeSpans": [
					{
						"scope": {
							"attributes": [
								{"key": "dup_scope", "value": {"stringValue": "safe_val"}},
								{"key": "dup_scope", "value": {"stringValue": "drop_val"}}
							]
						},
						"spans": [{"name": "scope_safe_then_drop", "traceId": "0102030405060708090a0b0c0d0e0f10", "spanId": "0102030405060708"}]
					},
					{
						"scope": {
							"attributes": [
								{"key": "dup_scope", "value": {"stringValue": "drop_val"}},
								{"key": "dup_scope", "value": {"stringValue": "safe_val"}}
							]
						},
						"spans": [
							{
								"name": "span_safe_then_drop",
								"traceId": "0102030405060708090a0b0c0d0e0f10",
								"spanId": "0102030405060708",
								"attributes": [
									{"key": "dup_span", "value": {"stringValue": "safe_val"}},
									{"key": "dup_span", "value": {"stringValue": "drop_val"}}
								]
							},
							{
								"name": "span_drop_then_safe_sampled",
								"traceId": "0102030405060708090a0b0c0d0e0f10",
								"spanId": "0102030405060709",
								"attributes": [
									{"key": "dup_span", "value": {"stringValue": "drop_val"}},
									{"key": "dup_span", "value": {"stringValue": "safe_val"}},
									{"key": "dup_sample", "value": {"stringValue": "other"}},
									{"key": "dup_sample", "value": {"stringValue": "sample"}}
								]
							},
							{
								"name": "span_drop_then_safe_unsampled",
								"traceId": "0102030405060708090a0b0c0d0e0f11",
								"spanId": "010203040506070a",
								"attributes": [
									{"key": "dup_span", "value": {"stringValue": "drop_val"}},
									{"key": "dup_span", "value": {"stringValue": "safe_val"}},
									{"key": "dup_sample", "value": {"stringValue": "sample"}},
									{"key": "dup_sample", "value": {"stringValue": "other"}}
								]
							}
						]
					}
				]
			}
		]
	}`)

	var u ptrace.JSONUnmarshaler
	td, err := u.UnmarshalTraces(rawJSON)
	require.NoError(t, err)

	ev.TransformTraces(td)

	require.Equal(t, 1, td.ResourceSpans().Len())
	rs := td.ResourceSpans().At(0)
	assertNoDuplicateKeysInMap(t, rs.Resource().Attributes())
	resVal, _ := rs.Resource().Attributes().Get("dup_res")
	assert.Equal(t, "safe_val", resVal.Str())

	require.Equal(t, 1, rs.ScopeSpans().Len())
	ss := rs.ScopeSpans().At(0)
	assertNoDuplicateKeysInMap(t, ss.Scope().Attributes())
	scopeVal, _ := ss.Scope().Attributes().Get("dup_scope")
	assert.Equal(t, "safe_val", scopeVal.Str())

	require.Equal(t, 2, ss.Spans().Len())

	sampledSpan := ss.Spans().At(0)
	assert.Equal(t, "span_drop_then_safe_sampled", sampledSpan.Name())
	assertNoDuplicateKeysInMap(t, sampledSpan.Attributes())
	spanVal, _ := sampledSpan.Attributes().Get("dup_span")
	assert.Equal(t, "safe_val", spanVal.Str())
	sampleVal, _ := sampledSpan.Attributes().Get("dup_sample")
	assert.Equal(t, "sample", sampleVal.Str())
	// Confirm TraceSamplingPolicy matched last duplicate ("sample") and stamped tracestate.
	assert.Contains(t, sampledSpan.TraceState().AsRaw(), "ot=")

	unsampledSpan := ss.Spans().At(1)
	assert.Equal(t, "span_drop_then_safe_unsampled", unsampledSpan.Name())
	assertNoDuplicateKeysInMap(t, unsampledSpan.Attributes())
	unsampledVal, _ := unsampledSpan.Attributes().Get("dup_sample")
	assert.Equal(t, "other", unsampledVal.Str())
	// Confirm TraceSamplingPolicy did NOT match trailing "other" (default-allow without stamping ot=).
	assert.NotContains(t, unsampledSpan.TraceState().AsRaw(), "ot=")
}

func TestTransform_NoPoliciesLeavesDataUntouched(t *testing.T) {
	ev, err := NewEvaluator(nil)
	require.NoError(t, err)

	var lu plog.JSONUnmarshaler
	ld, err := lu.UnmarshalLogs([]byte(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"attributes":[{"key":"k","value":{"stringValue":"1"}},{"key":"k","value":{"stringValue":"2"}}]}]}]}]}`))
	require.NoError(t, err)
	ev.TransformLogs(ld)
	assert.Equal(t, 2, ld.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes().Len())
}

// Verify direct Eval* methods also apply last-write-wins without requiring Transform*.
func TestDirectEval_DuplicateKeys(t *testing.T) {
	logEv, err := NewEvaluator([]googlepolicy.TransformationPolicy{
		mustPolicy(t, &policyv1.LogFilterPolicy{
			Id:     "drop-log",
			Action: policyv1.Action_ACTION_DROP.Enum(),
			Matchers: []*policyv1.LogMatcher{{
				Target: &policyv1.LogFieldSelector{
					Target: &policyv1.LogFieldSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"k"}},
					},
				},
				Predicate: strEqPredicate("drop"),
			}},
		}),
	})
	require.NoError(t, err)

	var lu plog.JSONUnmarshaler
	ldDrop, err := lu.UnmarshalLogs([]byte(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"attributes":[{"key":"k","value":{"stringValue":"safe"}},{"key":"k","value":{"stringValue":"drop"}}]}]}]}]}`))
	require.NoError(t, err)
	assert.True(t, logEv.EvalLog(LogContext{Record: ldDrop.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)}))

	ldSafe, err := lu.UnmarshalLogs([]byte(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"attributes":[{"key":"k","value":{"stringValue":"drop"}},{"key":"k","value":{"stringValue":"safe"}}]}]}]}]}`))
	require.NoError(t, err)
	assert.False(t, logEv.EvalLog(LogContext{Record: ldSafe.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)}))

	metricEv, err := NewEvaluator([]googlepolicy.TransformationPolicy{
		mustPolicy(t, &policyv1.MetricFilterPolicy{
			Id:     "drop-metric",
			Action: policyv1.Action_ACTION_DROP.Enum(),
			Matchers: []*policyv1.MetricMatcher{{
				Target: &policyv1.MetricFieldSelector{
					Target: &policyv1.MetricFieldSelector_DataPointAttributePath{
						DataPointAttributePath: &policyv1.AttributePath{Segments: []string{"k"}},
					},
				},
				Predicate: strEqPredicate("drop"),
			}},
		}),
	})
	require.NoError(t, err)

	var mu pmetric.JSONUnmarshaler
	mdDrop, err := mu.UnmarshalMetrics([]byte(`{"resourceMetrics":[{"scopeMetrics":[{"metrics":[{"name":"m","gauge":{"dataPoints":[{"asDouble":1,"attributes":[{"key":"k","value":{"stringValue":"safe"}},{"key":"k","value":{"stringValue":"drop"}}]}]}}]}]}]}`))
	require.NoError(t, err)
	mDrop := mdDrop.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0)
	assert.True(t, metricEv.EvalMetric(MetricContext{
		Metric:              mDrop,
		DatapointAttributes: mDrop.Gauge().DataPoints().At(0).Attributes(),
	}))

	mdSafe, err := mu.UnmarshalMetrics([]byte(`{"resourceMetrics":[{"scopeMetrics":[{"metrics":[{"name":"m","gauge":{"dataPoints":[{"asDouble":1,"attributes":[{"key":"k","value":{"stringValue":"drop"}},{"key":"k","value":{"stringValue":"safe"}}]}]}}]}]}]}`))
	require.NoError(t, err)
	mSafe := mdSafe.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0)
	assert.False(t, metricEv.EvalMetric(MetricContext{
		Metric:              mSafe,
		DatapointAttributes: mSafe.Gauge().DataPoints().At(0).Attributes(),
	}))

	traceEv, err := NewEvaluator([]googlepolicy.TransformationPolicy{
		mustPolicy(t, &policyv1.TraceFilterPolicy{
			Id: "drop-trace",
			Matchers: []*policyv1.TraceMatcher{{
				Target: &policyv1.TraceFieldSelector{
					Target: &policyv1.TraceFieldSelector_SpanAttributePath{
						SpanAttributePath: &policyv1.AttributePath{Segments: []string{"k"}},
					},
				},
				Predicate: strEqPredicate("drop"),
			}},
		}),
		mustPolicy(t, &policyv1.TraceSamplingPolicy{
			Id:              "sample-trace",
			SamplingPercent: 100.0,
			Matchers: []*policyv1.TraceMatcher{{
				Target: &policyv1.TraceFieldSelector{
					Target: &policyv1.TraceFieldSelector_SpanAttributePath{
						SpanAttributePath: &policyv1.AttributePath{Segments: []string{"s"}},
					},
				},
				Predicate: strEqPredicate("sample"),
			}},
		}),
	})
	require.NoError(t, err)

	var tu ptrace.JSONUnmarshaler
	tdDrop, err := tu.UnmarshalTraces([]byte(`{"resourceSpans":[{"scopeSpans":[{"spans":[{"name":"s","traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"0102030405060708","attributes":[{"key":"k","value":{"stringValue":"safe"}},{"key":"k","value":{"stringValue":"drop"}},{"key":"s","value":{"stringValue":"other"}},{"key":"s","value":{"stringValue":"sample"}}]}]}]}]}`))
	require.NoError(t, err)
	spanDrop := tdDrop.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0)
	assert.True(t, traceEv.EvalTrace(TraceContext{
		Span:     spanDrop,
		Resource: pcommon.NewResource(),
		Scope:    pcommon.NewInstrumentationScope(),
	}))
	assert.False(t, traceEv.EvalTraceSampling(TraceContext{
		Span:     spanDrop,
		Resource: pcommon.NewResource(),
		Scope:    pcommon.NewInstrumentationScope(),
	}))
	assert.Contains(t, spanDrop.TraceState().AsRaw(), "ot=")

	tdSafe, err := tu.UnmarshalTraces([]byte(`{"resourceSpans":[{"scopeSpans":[{"spans":[{"name":"s","traceId":"0102030405060708090a0b0c0d0e0f11","spanId":"0102030405060709","attributes":[{"key":"k","value":{"stringValue":"drop"}},{"key":"k","value":{"stringValue":"safe"}},{"key":"s","value":{"stringValue":"sample"}},{"key":"s","value":{"stringValue":"other"}}]}]}]}]}`))
	require.NoError(t, err)
	spanSafe := tdSafe.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0)
	assert.False(t, traceEv.EvalTrace(TraceContext{
		Span:     spanSafe,
		Resource: pcommon.NewResource(),
		Scope:    pcommon.NewInstrumentationScope(),
	}))
	assert.False(t, traceEv.EvalTraceSampling(TraceContext{
		Span:     spanSafe,
		Resource: pcommon.NewResource(),
		Scope:    pcommon.NewInstrumentationScope(),
	}))
	assert.NotContains(t, spanSafe.TraceState().AsRaw(), "ot=")
}
