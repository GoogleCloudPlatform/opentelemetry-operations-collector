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

package metricfilter

import (
	"testing"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/internal/matcher"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pmetric"
)

// newTestMetricBundle builds a monotonic delta Sum instrument carrying one
// datapoint, wrapped in a populated scope and resource.
func newTestMetricBundle() (pmetric.Metric, pmetric.ScopeMetrics, pmetric.ResourceMetrics) {
	md := pmetric.NewMetrics()
	rm := md.ResourceMetrics().AppendEmpty()
	rm.Resource().Attributes().PutStr("cloud.zone", "us-central1-a")

	sm := rm.ScopeMetrics().AppendEmpty()
	sm.Scope().SetName("my.library")
	sm.Scope().SetVersion("v1.2.3")
	sm.SetSchemaUrl("https://opentelemetry.io/schemas/1.24.0")
	sm.Scope().Attributes().PutStr("scope.tag", "backend")

	m := sm.Metrics().AppendEmpty()
	m.SetName("http.server.duration")
	m.SetDescription("Duration of inbound HTTP requests")
	m.SetUnit("ms")
	sum := m.SetEmptySum()
	sum.SetIsMonotonic(true)
	sum.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)

	dp := sum.DataPoints().AppendEmpty()
	attrs := dp.Attributes()
	attrs.PutStr("http.method", "GET")
	attrs.PutInt("http.status_code", 200)
	attrs.PutDouble("latency_seconds", 1.25)
	attrs.PutBool("feature.enabled", true)
	attrs.PutEmptyBytes("binary.id").FromRaw([]byte{0x01, 0x02, 0x03})

	roles := attrs.PutEmptySlice("user.roles")
	roles.AppendEmpty().SetStr("viewer")
	roles.AppendEmpty().SetStr("admin")

	meta := attrs.PutEmptyMap("metadata")
	meta.PutStr("env", "prod")

	items := attrs.PutEmptySlice("items")
	item0 := items.AppendEmpty().SetEmptyMap()
	item0.PutStr("id", "item-001")

	return m, sm, rm
}

// metricContext assembles the MetricContext the collector processor would build
// for the first datapoint of the given instrument.
func metricContext(m pmetric.Metric, scope pmetric.ScopeMetrics, res pmetric.ResourceMetrics) googlepolicy.MetricContext {
	ctx := googlepolicy.MetricContext{
		Metric:            m,
		Resource:          res.Resource(),
		Scope:             scope.Scope(),
		ResourceSchemaURL: res.SchemaUrl(),
		ScopeSchemaURL:    scope.SchemaUrl(),
	}

	switch m.Type() {
	case pmetric.MetricTypeGauge:
		if dps := m.Gauge().DataPoints(); dps.Len() > 0 {
			ctx.DatapointAttributes = dps.At(0).Attributes()
		}
	case pmetric.MetricTypeSum:
		ctx.AggregationTemporality = m.Sum().AggregationTemporality()
		if dps := m.Sum().DataPoints(); dps.Len() > 0 {
			ctx.DatapointAttributes = dps.At(0).Attributes()
		}
	case pmetric.MetricTypeHistogram:
		ctx.AggregationTemporality = m.Histogram().AggregationTemporality()
		if dps := m.Histogram().DataPoints(); dps.Len() > 0 {
			ctx.DatapointAttributes = dps.At(0).Attributes()
		}
	case pmetric.MetricTypeExponentialHistogram:
		ctx.AggregationTemporality = m.ExponentialHistogram().AggregationTemporality()
		if dps := m.ExponentialHistogram().DataPoints(); dps.Len() > 0 {
			ctx.DatapointAttributes = dps.At(0).Attributes()
		}
	case pmetric.MetricTypeSummary:
		if dps := m.Summary().DataPoints(); dps.Len() > 0 {
			ctx.DatapointAttributes = dps.At(0).Attributes()
		}
	}

	return ctx
}

func evalMetric(pol *Policy, m pmetric.Metric, scope pmetric.ScopeMetrics, res pmetric.ResourceMetrics) googlepolicy.FilterResult {
	return pol.FilterMetric(metricContext(m, scope, res))
}

func matchesMetric(pol *Policy, m pmetric.Metric, scope pmetric.ScopeMetrics, res pmetric.ResourceMetrics) bool {
	return pol.matchesContext(metricContext(m, scope, res))
}

// descriptorTarget and friends keep the deeply nested selector literals out of
// the table bodies.
func descriptorTarget(f policyv1.MetricDescriptorField) *policyv1.MetricFieldSelector {
	return &policyv1.MetricFieldSelector{
		Target: &policyv1.MetricFieldSelector_DescriptorField{DescriptorField: f},
	}
}

func scopeFieldTarget(f policyv1.ScopeField) *policyv1.MetricFieldSelector {
	return &policyv1.MetricFieldSelector{
		Target: &policyv1.MetricFieldSelector_ScopeField{ScopeField: f},
	}
}

func datapointTarget(path ...string) *policyv1.MetricFieldSelector {
	return &policyv1.MetricFieldSelector{
		Target: &policyv1.MetricFieldSelector_DataPointAttributePath{
			DataPointAttributePath: &policyv1.AttributePath{Segments: path},
		},
	}
}

func resourceTarget(path ...string) *policyv1.MetricFieldSelector {
	return &policyv1.MetricFieldSelector{
		Target: &policyv1.MetricFieldSelector_ResourceAttributePath{
			ResourceAttributePath: &policyv1.AttributePath{Segments: path},
		},
	}
}

func scopeAttrTarget(path ...string) *policyv1.MetricFieldSelector {
	return &policyv1.MetricFieldSelector{
		Target: &policyv1.MetricFieldSelector_ScopeAttributePath{
			ScopeAttributePath: &policyv1.AttributePath{Segments: path},
		},
	}
}

func stringValue(s string) *policyv1.Value {
	return &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: s}}
}

// mustExtract compiles a selector into its target extractor, so tests can probe
// the (value, exists) pair directly instead of inferring it from a predicate.
func mustExtract(t *testing.T, target *policyv1.MetricFieldSelector) matcher.MetricTargetExtractor {
	t.Helper()
	extract, err := matcher.CompileMetricExtractor(target)
	require.NoError(t, err)
	return extract
}

func TestPolicyValidationErrors(t *testing.T) {
	tests := []struct {
		name      string
		proto     *policyv1.MetricFilterPolicy
		errExpect error
	}{
		{
			name:      "nil proto",
			proto:     nil,
			errExpect: ErrNilProto,
		},
		{
			name: "missing id",
			proto: &policyv1.MetricFilterPolicy{
				Id:     "",
				Action: policyv1.Action_ACTION_DROP.Enum(),
				Matchers: []*policyv1.MetricMatcher{
					{
						Target:    descriptorTarget(policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_NAME),
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
					},
				},
			},
			errExpect: ErrMissingID,
		},
		{
			name: "missing action",
			proto: &policyv1.MetricFilterPolicy{
				Id:     "p1",
				Action: policyv1.Action_ACTION_UNSPECIFIED.Enum(),
				Matchers: []*policyv1.MetricMatcher{
					{
						Target:    descriptorTarget(policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_NAME),
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
					},
				},
			},
			errExpect: ErrMissingAction,
		},
		{
			name: "invalid action",
			proto: &policyv1.MetricFilterPolicy{
				Id:     "p1-invalid-action",
				Action: policyv1.Action(99).Enum(),
				Matchers: []*policyv1.MetricMatcher{
					{
						Target:    descriptorTarget(policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_NAME),
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
					},
				},
			},
			errExpect: ErrMissingAction,
		},
		{
			name: "missing matchers",
			proto: &policyv1.MetricFilterPolicy{
				Id:       "p2",
				Action:   policyv1.Action_ACTION_DROP.Enum(),
				Matchers: []*policyv1.MetricMatcher{},
			},
			errExpect: ErrMissingMatchers,
		},
		{
			name: "matcher missing target",
			proto: &policyv1.MetricFilterPolicy{
				Id:     "p3",
				Action: policyv1.Action_ACTION_DROP.Enum(),
				Matchers: []*policyv1.MetricMatcher{
					{
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
					},
				},
			},
			errExpect: ErrMissingTarget,
		},
		{
			name: "matcher empty target oneof",
			proto: &policyv1.MetricFilterPolicy{
				Id:     "p3-empty-oneof",
				Action: policyv1.Action_ACTION_DROP.Enum(),
				Matchers: []*policyv1.MetricMatcher{
					{
						Target:    &policyv1.MetricFieldSelector{},
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
					},
				},
			},
			errExpect: ErrMissingTarget,
		},
		{
			name: "matcher unspecified descriptor field",
			proto: &policyv1.MetricFilterPolicy{
				Id:     "p3-unspecified-descriptor",
				Action: policyv1.Action_ACTION_DROP.Enum(),
				Matchers: []*policyv1.MetricMatcher{
					{
						Target:    descriptorTarget(policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_UNSPECIFIED),
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
					},
				},
			},
			errExpect: assert.AnError,
		},
		{
			name: "matcher unspecified scope field",
			proto: &policyv1.MetricFilterPolicy{
				Id:     "p3-unspecified-scope",
				Action: policyv1.Action_ACTION_DROP.Enum(),
				Matchers: []*policyv1.MetricMatcher{
					{
						Target:    scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_UNSPECIFIED),
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
					},
				},
			},
			errExpect: assert.AnError,
		},
		{
			name: "matcher empty attribute path",
			proto: &policyv1.MetricFilterPolicy{
				Id:     "p3-empty-path",
				Action: policyv1.Action_ACTION_DROP.Enum(),
				Matchers: []*policyv1.MetricMatcher{
					{
						Target:    datapointTarget(),
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
					},
				},
			},
			errExpect: assert.AnError,
		},
		{
			name: "matcher empty resource attribute path",
			proto: &policyv1.MetricFilterPolicy{
				Id:     "p3-empty-resource-path",
				Action: policyv1.Action_ACTION_DROP.Enum(),
				Matchers: []*policyv1.MetricMatcher{
					{
						Target:    resourceTarget(),
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
					},
				},
			},
			errExpect: assert.AnError,
		},
		{
			name: "matcher empty scope attribute path",
			proto: &policyv1.MetricFilterPolicy{
				Id:     "p3-empty-scope-path",
				Action: policyv1.Action_ACTION_DROP.Enum(),
				Matchers: []*policyv1.MetricMatcher{
					{
						Target:    scopeAttrTarget(),
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
					},
				},
			},
			errExpect: assert.AnError,
		},
		{
			name: "matcher nil datapoint attribute path",
			proto: &policyv1.MetricFilterPolicy{
				Id:     "p3-nil-datapoint-path",
				Action: policyv1.Action_ACTION_DROP.Enum(),
				Matchers: []*policyv1.MetricMatcher{
					{
						Target: &policyv1.MetricFieldSelector{
							Target: &policyv1.MetricFieldSelector_DataPointAttributePath{},
						},
						Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
					},
				},
			},
			errExpect: assert.AnError,
		},
		{
			name: "matcher missing predicate",
			proto: &policyv1.MetricFilterPolicy{
				Id:     "p4",
				Action: policyv1.Action_ACTION_DROP.Enum(),
				Matchers: []*policyv1.MetricMatcher{
					{
						Target: descriptorTarget(policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_NAME),
					},
				},
			},
			errExpect: ErrMissingPredicate,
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
	metric, scope, res := newTestMetricBundle()

	t.Run("Action DROP matching metric", func(t *testing.T) {
		pb := &policyv1.MetricFilterPolicy{
			Id:     "drop-duration-histogram",
			Action: policyv1.Action_ACTION_DROP.Enum(),
			Matchers: []*policyv1.MetricMatcher{
				{
					Target: descriptorTarget(policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_NAME),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Glob{
						Glob: "http.server.*",
					}},
				},
			},
		}

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.Equal(t, "drop-duration-histogram", pol.PolicyName())
		assert.Equal(t, PolicyType, pol.PolicyType())
		assert.Equal(t, googlepolicy.PolicyClassTransformation, pol.PolicyClass())
		assert.Equal(t, []googlepolicy.Signal{googlepolicy.SignalMetrics}, pol.TargetSignals())
		assert.Equal(t, policyv1.Action_ACTION_DROP, pol.Action())
		assert.Same(t, pb, pol.Proto())
		assert.NoError(t, pol.Validate())

		assert.True(t, matchesMetric(pol, metric, scope, res))
		assert.Equal(t, googlepolicy.FilterDrop, evalMetric(pol, metric, scope, res))
	})

	t.Run("Action DROP non-matching metric", func(t *testing.T) {
		pb := &policyv1.MetricFilterPolicy{
			Id:     "drop-non-matching",
			Action: policyv1.Action_ACTION_DROP.Enum(),
			Matchers: []*policyv1.MetricMatcher{
				{
					Target: descriptorTarget(policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_NAME),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: stringValue("system.cpu.load"),
					}},
				},
			},
		}

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)

		assert.False(t, matchesMetric(pol, metric, scope, res))
		assert.Equal(t, googlepolicy.FilterNoMatch, evalMetric(pol, metric, scope, res))
	})

	t.Run("Action KEEP matching metric", func(t *testing.T) {
		pb := &policyv1.MetricFilterPolicy{
			Id:     "keep-sum",
			Action: policyv1.Action_ACTION_KEEP.Enum(),
			Matchers: []*policyv1.MetricMatcher{
				{
					Target: descriptorTarget(policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_TYPE),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: stringValue("SUM"),
					}},
				},
			},
		}

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)

		assert.True(t, matchesMetric(pol, metric, scope, res))
		// Matching KEEP policy evaluates to FilterKeep (exemption)
		assert.Equal(t, googlepolicy.FilterKeep, evalMetric(pol, metric, scope, res))
	})

	t.Run("Action KEEP non-matching metric", func(t *testing.T) {
		pb := &policyv1.MetricFilterPolicy{
			Id:     "keep-histogram-only",
			Action: policyv1.Action_ACTION_KEEP.Enum(),
			Matchers: []*policyv1.MetricMatcher{
				{
					Target: descriptorTarget(policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_TYPE),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: stringValue("HISTOGRAM"),
					}},
				},
			},
		}

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)

		assert.False(t, matchesMetric(pol, metric, scope, res))
		// Non-matching KEEP policy evaluates to FilterNoMatch: KEEP is an
		// exemption and never prunes on its own.
		assert.Equal(t, googlepolicy.FilterNoMatch, evalMetric(pol, metric, scope, res))
	})

	t.Run("Multiple matchers AND semantics", func(t *testing.T) {
		pb := &policyv1.MetricFilterPolicy{
			Id:     "and-matchers",
			Action: policyv1.Action_ACTION_DROP.Enum(),
			Matchers: []*policyv1.MetricMatcher{
				{
					Target: descriptorTarget(policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_NAME),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: stringValue("http.server.duration"),
					}},
				},
				{
					Target: descriptorTarget(policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_TYPE),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: stringValue("SUM"),
					}},
				},
			},
		}

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.True(t, matchesMetric(pol, metric, scope, res))

		// If one matcher does not match, the entire policy should not match
		pb.Matchers[1].Predicate = &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
			Equality: stringValue("HISTOGRAM"),
		}}
		pol2, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.False(t, matchesMetric(pol2, metric, scope, res))
	})

	t.Run("Negate matcher", func(t *testing.T) {
		pb := &policyv1.MetricFilterPolicy{
			Id:     "negate-test",
			Action: policyv1.Action_ACTION_DROP.Enum(),
			Matchers: []*policyv1.MetricMatcher{
				{
					Target: datapointTarget("http.method"),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: stringValue("POST"), // does not match GET
					}},
					Negated: true, // negated -> true
				},
			},
		}

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.True(t, matchesMetric(pol, metric, scope, res))

		// Without negate the same matcher must not match.
		pb.Matchers[0].Negated = false
		pol2, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.False(t, matchesMetric(pol2, metric, scope, res))
	})

	t.Run("Resource, scope attribute, and scope field selectors", func(t *testing.T) {
		pb := &policyv1.MetricFilterPolicy{
			Id:     "res-scope-test",
			Action: policyv1.Action_ACTION_DROP.Enum(),
			Matchers: []*policyv1.MetricMatcher{
				{
					Target: resourceTarget("cloud.zone"),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: stringValue("us-central1-a"),
					}},
				},
				{
					Target: scopeAttrTarget("scope.tag"),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: stringValue("backend"),
					}},
				},
				{
					Target: scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_NAME),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: stringValue("my.library"),
					}},
				},
				{
					Target: scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_VERSION),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: stringValue("v1.2.3"),
					}},
				},
				{
					Target: scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_SCHEMA_URL),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: stringValue("https://opentelemetry.io/schemas/1.24.0"),
					}},
				},
			},
		}

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.True(t, matchesMetric(pol, metric, scope, res))
	})

	t.Run("Typed datapoint attribute matchers", func(t *testing.T) {
		pb := &policyv1.MetricFilterPolicy{
			Id:     "typed-test",
			Action: policyv1.Action_ACTION_DROP.Enum(),
			Matchers: []*policyv1.MetricMatcher{
				{
					Target: datapointTarget("feature.enabled"),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: &policyv1.Value{Kind: &policyv1.Value_BoolValue{BoolValue: true}},
					}},
				},
				{
					Target: datapointTarget("latency_seconds"),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: &policyv1.Value{Kind: &policyv1.Value_DoubleValue{DoubleValue: 1.25}},
					}},
				},
				{
					Target: datapointTarget("binary.id"),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
						Equality: &policyv1.Value{Kind: &policyv1.Value_BytesValue{BytesValue: []byte{0x01, 0x02, 0x03}}},
					}},
				},
				{
					Target: datapointTarget("http.status_code"),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_InclusiveMinimum{
						InclusiveMinimum: &policyv1.NumericValue{Kind: &policyv1.NumericValue_IntValue{IntValue: 200}},
					}},
				},
				{
					Target: datapointTarget("http.status_code"),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_ExclusiveMaximum{
						ExclusiveMaximum: &policyv1.NumericValue{Kind: &policyv1.NumericValue_IntValue{IntValue: 300}},
					}},
				},
				{
					Target: datapointTarget("latency_seconds"),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_ExclusiveMinimum{
						ExclusiveMinimum: &policyv1.NumericValue{Kind: &policyv1.NumericValue_DoubleValue{DoubleValue: 1.0}},
					}},
				},
				{
					Target: datapointTarget("latency_seconds"),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_InclusiveMaximum{
						InclusiveMaximum: &policyv1.NumericValue{Kind: &policyv1.NumericValue_DoubleValue{DoubleValue: 1.25}},
					}},
				},
				{
					Target: datapointTarget("user.roles"),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Containment{
						Containment: stringValue("admin"),
					}},
				},
				{
					Target:    datapointTarget("metadata", "env"),
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
				},
			},
		}

		pol, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.True(t, matchesMetric(pol, metric, scope, res))
	})
}

func TestMetricDescriptorFieldSelectors(t *testing.T) {
	metric, scope, res := newTestMetricBundle()
	ctx := metricContext(metric, scope, res)

	tests := []struct {
		name       string
		field      policyv1.MetricDescriptorField
		wantValue  any
		wantExists bool
	}{
		{
			name:       "NAME",
			field:      policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_NAME,
			wantValue:  "http.server.duration",
			wantExists: true,
		},
		{
			name:       "DESCRIPTION",
			field:      policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_DESCRIPTION,
			wantValue:  "Duration of inbound HTTP requests",
			wantExists: true,
		},
		{
			name:       "UNIT",
			field:      policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_UNIT,
			wantValue:  "ms",
			wantExists: true,
		},
		{
			name:       "TYPE",
			field:      policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_TYPE,
			wantValue:  "SUM",
			wantExists: true,
		},
		{
			name:       "AGGREGATION_TEMPORALITY",
			field:      policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_AGGREGATION_TEMPORALITY,
			wantValue:  "DELTA",
			wantExists: true,
		},
		{
			name:       "IS_MONOTONIC",
			field:      policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_IS_MONOTONIC,
			wantValue:  true,
			wantExists: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			extract := mustExtract(t, descriptorTarget(tt.field))
			val, exists := extract(ctx)
			assert.Equal(t, tt.wantExists, exists)
			assert.Equal(t, tt.wantValue, val)
		})
	}

	t.Run("empty descriptor strings report absent", func(t *testing.T) {
		bare := pmetric.NewMetric()
		bare.SetEmptyGauge()
		bareCtx := googlepolicy.MetricContext{Metric: bare}

		for _, field := range []policyv1.MetricDescriptorField{
			policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_NAME,
			policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_DESCRIPTION,
			policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_UNIT,
		} {
			extract := mustExtract(t, descriptorTarget(field))
			val, exists := extract(bareCtx)
			assert.False(t, exists, "field %v", field)
			assert.Nil(t, val, "field %v", field)
		}
	})
}

func TestMetricAttributeAndScopeSelectors(t *testing.T) {
	metric, scope, res := newTestMetricBundle()
	ctx := metricContext(metric, scope, res)

	tests := []struct {
		name       string
		target     *policyv1.MetricFieldSelector
		wantValue  any
		wantExists bool
	}{
		{
			name:       "DatapointAttribute",
			target:     datapointTarget("http.method"),
			wantValue:  "GET",
			wantExists: true,
		},
		{
			name:       "DatapointAttribute missing key",
			target:     datapointTarget("no.such.key"),
			wantValue:  nil,
			wantExists: false,
		},
		{
			name:       "ResourceAttribute",
			target:     resourceTarget("cloud.zone"),
			wantValue:  "us-central1-a",
			wantExists: true,
		},
		{
			name:       "ResourceAttribute missing key",
			target:     resourceTarget("no.such.key"),
			wantValue:  nil,
			wantExists: false,
		},
		{
			name:       "ScopeAttribute",
			target:     scopeAttrTarget("scope.tag"),
			wantValue:  "backend",
			wantExists: true,
		},
		{
			name:       "ScopeAttribute missing key",
			target:     scopeAttrTarget("no.such.key"),
			wantValue:  nil,
			wantExists: false,
		},
		{
			name:       "ScopeField NAME",
			target:     scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_NAME),
			wantValue:  "my.library",
			wantExists: true,
		},
		{
			name:       "ScopeField VERSION",
			target:     scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_VERSION),
			wantValue:  "v1.2.3",
			wantExists: true,
		},
		{
			name:       "ScopeField SCHEMA_URL",
			target:     scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_SCHEMA_URL),
			wantValue:  "https://opentelemetry.io/schemas/1.24.0",
			wantExists: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			extract := mustExtract(t, tt.target)
			val, exists := extract(ctx)
			assert.Equal(t, tt.wantExists, exists)
			assert.Equal(t, tt.wantValue, val)
		})
	}

	t.Run("zero-valued resource and scope report absent", func(t *testing.T) {
		empty := googlepolicy.MetricContext{Metric: metric}

		for _, target := range []*policyv1.MetricFieldSelector{
			resourceTarget("cloud.zone"),
			scopeAttrTarget("scope.tag"),
			scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_NAME),
			scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_VERSION),
			scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_SCHEMA_URL),
		} {
			extract := mustExtract(t, target)
			_, exists := extract(empty)
			assert.False(t, exists)
		}
	})
}

func TestIsMonotonicOnlyExistsForSum(t *testing.T) {
	extract := mustExtract(t, descriptorTarget(policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_IS_MONOTONIC))

	tests := []struct {
		name       string
		setup      func(m pmetric.Metric)
		wantValue  any
		wantExists bool
	}{
		{
			name:       "Sum monotonic",
			setup:      func(m pmetric.Metric) { m.SetEmptySum().SetIsMonotonic(true) },
			wantValue:  true,
			wantExists: true,
		},
		{
			name:       "Sum non-monotonic",
			setup:      func(m pmetric.Metric) { m.SetEmptySum().SetIsMonotonic(false) },
			wantValue:  false,
			wantExists: true,
		},
		{
			name:       "Gauge",
			setup:      func(m pmetric.Metric) { m.SetEmptyGauge() },
			wantValue:  nil,
			wantExists: false,
		},
		{
			name:       "Histogram",
			setup:      func(m pmetric.Metric) { m.SetEmptyHistogram() },
			wantValue:  nil,
			wantExists: false,
		},
		{
			name:       "ExponentialHistogram",
			setup:      func(m pmetric.Metric) { m.SetEmptyExponentialHistogram() },
			wantValue:  nil,
			wantExists: false,
		},
		{
			name:       "Summary",
			setup:      func(m pmetric.Metric) { m.SetEmptySummary() },
			wantValue:  nil,
			wantExists: false,
		},
		{
			name:       "Empty instrument",
			setup:      func(_ pmetric.Metric) {},
			wantValue:  nil,
			wantExists: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := pmetric.NewMetric()
			m.SetName("some.metric")
			tt.setup(m)

			val, exists := extract(googlepolicy.MetricContext{Metric: m})
			assert.Equal(t, tt.wantExists, exists)
			assert.Equal(t, tt.wantValue, val)
		})
	}
}

func TestAggregationTemporalitySelector(t *testing.T) {
	extract := mustExtract(t, descriptorTarget(policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_AGGREGATION_TEMPORALITY))

	tests := []struct {
		name         string
		temporality  pmetric.AggregationTemporality
		wantValue    any
		wantExists   bool
		wantAbsentDP bool
	}{
		{
			name:        "delta",
			temporality: pmetric.AggregationTemporalityDelta,
			wantValue:   "DELTA",
			wantExists:  true,
		},
		{
			name:        "cumulative",
			temporality: pmetric.AggregationTemporalityCumulative,
			wantValue:   "CUMULATIVE",
			wantExists:  true,
		},
		{
			// Gauges and summaries carry no temporality; the field must read as
			// absent rather than as the "UNSPECIFIED" string.
			name:        "unspecified",
			temporality: pmetric.AggregationTemporalityUnspecified,
			wantValue:   nil,
			wantExists:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := pmetric.NewMetric()
			m.SetName("some.metric")
			m.SetEmptySum()

			val, exists := extract(googlepolicy.MetricContext{
				Metric:                 m,
				AggregationTemporality: tt.temporality,
			})
			assert.Equal(t, tt.wantExists, exists)
			assert.Equal(t, tt.wantValue, val)
		})
	}
}

func TestMetricTypeString(t *testing.T) {
	tests := []struct {
		name  string
		input pmetric.MetricType
		want  string
	}{
		{name: "gauge", input: pmetric.MetricTypeGauge, want: "GAUGE"},
		{name: "sum", input: pmetric.MetricTypeSum, want: "SUM"},
		{name: "histogram", input: pmetric.MetricTypeHistogram, want: "HISTOGRAM"},
		{name: "exponential histogram", input: pmetric.MetricTypeExponentialHistogram, want: "EXPONENTIAL_HISTOGRAM"},
		{name: "summary", input: pmetric.MetricTypeSummary, want: "SUMMARY"},
		{name: "empty", input: pmetric.MetricTypeEmpty, want: "UNSPECIFIED"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, MetricTypeString(tt.input))
		})
	}
}

func TestTemporalityString(t *testing.T) {
	tests := []struct {
		name  string
		input pmetric.AggregationTemporality
		want  string
	}{
		{name: "delta", input: pmetric.AggregationTemporalityDelta, want: "DELTA"},
		{name: "cumulative", input: pmetric.AggregationTemporalityCumulative, want: "CUMULATIVE"},
		{name: "unspecified", input: pmetric.AggregationTemporalityUnspecified, want: "UNSPECIFIED"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, TemporalityString(tt.input))
		})
	}
}

func TestIsDatapointLevel(t *testing.T) {
	tests := []struct {
		name    string
		targets []*policyv1.MetricFieldSelector
		want    bool
	}{
		{
			name:    "descriptor field only",
			targets: []*policyv1.MetricFieldSelector{descriptorTarget(policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_NAME)},
			want:    false,
		},
		{
			name: "resource, scope attribute, and scope field only",
			targets: []*policyv1.MetricFieldSelector{
				resourceTarget("cloud.zone"),
				scopeAttrTarget("scope.tag"),
				scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_NAME),
			},
			want: false,
		},
		{
			name:    "datapoint attribute only",
			targets: []*policyv1.MetricFieldSelector{datapointTarget("http.method")},
			want:    true,
		},
		{
			name: "mixed instrument and datapoint level",
			targets: []*policyv1.MetricFieldSelector{
				descriptorTarget(policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_NAME),
				datapointTarget("http.method"),
			},
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pb := &policyv1.MetricFilterPolicy{
				Id:     "datapoint-level",
				Action: policyv1.Action_ACTION_DROP.Enum(),
			}
			for _, target := range tt.targets {
				pb.Matchers = append(pb.Matchers, &policyv1.MetricMatcher{
					Target:    target,
					Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
				})
			}

			pol, err := NewPolicyFromProto(pb)
			require.NoError(t, err)
			assert.Equal(t, tt.want, pol.IsDatapointLevel())
		})
	}
}

func TestNestedAttributePathTraversal(t *testing.T) {
	metric, scope, res := newTestMetricBundle()
	ctx := metricContext(metric, scope, res)

	tests := []struct {
		name       string
		path       []string
		wantValue  any
		wantExists bool
	}{
		{
			name:       "map descent",
			path:       []string{"metadata", "env"},
			wantValue:  "prod",
			wantExists: true,
		},
		{
			name:       "map descent missing key",
			path:       []string{"metadata", "missing"},
			wantValue:  nil,
			wantExists: false,
		},
		{
			name:       "slice traversal into scalar element is unsupported",
			path:       []string{"user.roles", "1"},
			wantValue:  nil,
			wantExists: false,
		},
		{
			name:       "slice traversal into nested map is unsupported",
			path:       []string{"items", "0", "id"},
			wantValue:  nil,
			wantExists: false,
		},
		{
			name:       "slice traversal with non-numeric segment is unsupported",
			path:       []string{"user.roles", "not_an_int"},
			wantValue:  nil,
			wantExists: false,
		},
		{
			name:       "descend into scalar",
			path:       []string{"http.method", "deeper"},
			wantValue:  nil,
			wantExists: false,
		},
		{
			name:       "whole slice value",
			path:       []string{"user.roles"},
			wantValue:  []any{"viewer", "admin"},
			wantExists: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			extract := mustExtract(t, datapointTarget(tt.path...))
			val, exists := extract(ctx)
			assert.Equal(t, tt.wantExists, exists)
			assert.Equal(t, tt.wantValue, val)
		})
	}
}

func TestDriverLoadPolicy(t *testing.T) {
	raw := map[string]any{
		"type":   "metric_filter",
		"id":     "loaded-via-driver",
		"action": "ACTION_DROP",
		"matchers": []any{
			map[string]any{
				"target": map[string]any{
					"descriptor_field": "METRIC_DESCRIPTOR_FIELD_NAME",
				},
				"predicate": map[string]any{
					"equality": map[string]any{
						"string_value": "drop.this.metric",
					},
				},
			},
		},
	}

	p, err := googlepolicy.LoadPolicy(PolicyType, raw)
	require.NoError(t, err)
	assert.Equal(t, "loaded-via-driver", p.PolicyName())
	assert.Equal(t, PolicyType, p.PolicyType())
	assert.Equal(t, googlepolicy.PolicyClassTransformation, p.PolicyClass())

	mpe, ok := p.(googlepolicy.MetricFilterPolicyEvaluator)
	require.True(t, ok)
	assert.False(t, mpe.IsDatapointLevel())

	metric, scope, res := newTestMetricBundle()
	metric.SetName("drop.this.metric")
	assert.Equal(t, googlepolicy.FilterDrop, mpe.FilterMetric(metricContext(metric, scope, res)))

	metric.SetName("keep.this.metric")
	assert.Equal(t, googlepolicy.FilterNoMatch, mpe.FilterMetric(metricContext(metric, scope, res)))
}

// TestDriverLoadPolicyErrors covers the failure paths of Driver.LoadPolicy.
// Loading goes through googlepolicy.LoadPolicy, the way the policy manager does
// it.
func TestDriverLoadPolicyErrors(t *testing.T) {
	tests := []struct {
		name    string
		raw     map[string]any
		wantErr error
	}{
		{
			name: "empty id",
			raw: map[string]any{
				"type":   "metric_filter",
				"id":     "",
				"action": "ACTION_DROP",
				"matchers": []any{
					map[string]any{
						"target": map[string]any{
							"descriptor_field": "METRIC_DESCRIPTOR_FIELD_NAME",
						},
						"predicate": map[string]any{"existence": map[string]any{}},
					},
				},
			},
			wantErr: googlepolicy.ErrPolicyFailedValidation,
		},
		{
			name: "missing action due to typo'd top-level field",
			raw: map[string]any{
				"type":    "metric_filter",
				"id":      "typo-policy",
				"actions": "ACTION_DROP", // unknown field rejected by DiscardUnknown: false -> load error
				"matchers": []any{
					map[string]any{
						"target": map[string]any{
							"descriptor_field": "METRIC_DESCRIPTOR_FIELD_NAME",
						},
						"predicate": map[string]any{"existence": map[string]any{}},
					},
				},
			},
			wantErr: googlepolicy.ErrPolicyFailedToLoad,
		},
		{
			name: "missing target due to typo'd nested field",
			raw: map[string]any{
				"type":   "metric_filter",
				"id":     "typo-nested",
				"action": "ACTION_DROP",
				"matchers": []any{
					map[string]any{
						"target": map[string]any{
							"descriptor_fields": "METRIC_DESCRIPTOR_FIELD_NAME", // unknown field rejected by DiscardUnknown: false -> load error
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
				"type":   "metric_filter",
				"id":     "bad-enum",
				"action": "ACTION_NOPE",
			},
			wantErr: googlepolicy.ErrPolicyFailedToLoad,
		},
		{
			name: "unrecognized numeric enum value",
			raw: map[string]any{
				"type":   "metric_filter",
				"id":     "bad-enum-num",
				"action": 999,
				"matchers": []any{
					map[string]any{
						"target": map[string]any{
							"descriptor_field": "METRIC_DESCRIPTOR_FIELD_NAME",
						},
						"predicate": map[string]any{"existence": map[string]any{}},
					},
				},
			},
			wantErr: googlepolicy.ErrPolicyFailedValidation,
		},
		{
			name: "valid json but invalid policy",
			raw: map[string]any{
				"type":   "metric_filter",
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
				"type": "metric_filter",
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

// --- Helpers for the table-driven tests below, mirroring the conventions used
// by the logfilter and tracefilter test suites. ---

func equalsString(s string) *policyv1.Predicate {
	return &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{Equality: stringValue(s)}}
}

func equalsBool(b bool) *policyv1.Predicate {
	return &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
		Equality: &policyv1.Value{Kind: &policyv1.Value_BoolValue{BoolValue: b}},
	}}
}

func containsString(s string) *policyv1.Predicate {
	return &policyv1.Predicate{Kind: &policyv1.Predicate_Containment{Containment: stringValue(s)}}
}

// dropPolicy builds a single-matcher ACTION_DROP policy around target/predicate.
func dropPolicy(id string, target *policyv1.MetricFieldSelector, predicate *policyv1.Predicate, negate bool) *policyv1.MetricFilterPolicy {
	return &policyv1.MetricFilterPolicy{
		Id:     id,
		Action: policyv1.Action_ACTION_DROP.Enum(),
		Matchers: []*policyv1.MetricMatcher{
			{
				Target:    target,
				Predicate: predicate,
				Negated:   negate,
			},
		},
	}
}

// mustDropPolicy compiles a single-matcher ACTION_DROP policy or fails the test.
func mustDropPolicy(t *testing.T, id string, target *policyv1.MetricFieldSelector, predicate *policyv1.Predicate, negate bool) *Policy {
	t.Helper()
	pol, err := NewPolicyFromProto(dropPolicy(id, target, predicate, negate))
	require.NoError(t, err)
	return pol
}

// instrumentContext wraps a bare instrument (no resource, no scope) in the
// MetricContext the processor would build for it, including the aggregation
// temporality it carries.
func instrumentContext(m pmetric.Metric) googlepolicy.MetricContext {
	ctx := googlepolicy.MetricContext{Metric: m}
	switch m.Type() {
	case pmetric.MetricTypeSum:
		ctx.AggregationTemporality = m.Sum().AggregationTemporality()
	case pmetric.MetricTypeHistogram:
		ctx.AggregationTemporality = m.Histogram().AggregationTemporality()
	case pmetric.MetricTypeExponentialHistogram:
		ctx.AggregationTemporality = m.ExponentialHistogram().AggregationTemporality()
	}
	return ctx
}

func TestPolicyMetadata(t *testing.T) {
	pb := dropPolicy(
		"metadata-policy",
		descriptorTarget(policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_NAME),
		&policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}},
		false,
	)
	pol, err := NewPolicyFromProto(pb)
	require.NoError(t, err)

	assert.Equal(t, "metadata-policy", pol.PolicyName())
	assert.Equal(t, PolicyType, pol.PolicyType())
	assert.Equal(t, googlepolicy.PolicyClassTransformation, pol.PolicyClass())
	assert.Equal(t, []googlepolicy.Signal{googlepolicy.SignalMetrics}, pol.TargetSignals())
	assert.Equal(t, policyv1.Action_ACTION_DROP, pol.Action())
	assert.NoError(t, pol.Validate())

	// Proto() hands back the very message the policy was compiled from, which
	// is what the registry relies on to re-serialize an active policy set.
	got, ok := pol.Proto().(*policyv1.MetricFilterPolicy)
	require.True(t, ok)
	assert.Same(t, pb, got)
}

// TestDriverLoadsFromProto covers the path a policy delivered over xDS takes:
// the registered driver is handed the decoded message and compiles it, with no
// serialization in between. The proto reaching the constructor unchanged is the
// property that matters -- it is what makes the round trip removable.
func TestDriverLoadsFromProto(t *testing.T) {
	pb := dropPolicy("from-proto", descriptorTarget(policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_NAME), equalsString("drop.me"), false)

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

// TestValidateNilProto covers the defensive nil-proto arm of Validate. A Policy
// can only reach this state by being constructed directly (NewPolicyFromProto
// rejects a nil proto up front), so the guard is exercised in-package.
func TestValidateNilProto(t *testing.T) {
	assert.ErrorIs(t, (&Policy{}).Validate(), ErrNilProto)
}

// TestFilterMetricUnknownActionFailsClosed covers the defensive default arm
// of FilterMetric. NewPolicyFromProto rejects any action other than
// KEEP/DROP, so the only way in is direct construction; the contract being
// pinned is that an unrecognized action degrades to FilterNoMatch (telemetry
// passes through) instead of silently dropping datapoints.
func TestFilterMetricUnknownActionFailsClosed(t *testing.T) {
	pol := &Policy{
		proto: &policyv1.MetricFilterPolicy{
			Id:     "unknown-action",
			Action: policyv1.Action(99).Enum(),
		},
	}
	// No matchers => matchesContext is vacuously true, so evaluation reaches
	// the action switch.
	metric, scope, res := newTestMetricBundle()
	require.True(t, matchesMetric(pol, metric, scope, res))
	assert.Equal(t, googlepolicy.FilterNoMatch, evalMetric(pol, metric, scope, res))
}

// TestUnsetDescriptorStringFieldsReportAbsent verifies that unset first-class
// descriptor string fields (Name, Description, Unit) report (nil, false) so they
// do not falsely match value-comparing predicates (like permissive globs or
// `equals: ""`).
func TestUnsetDescriptorStringFieldsReportAbsent(t *testing.T) {
	fields := []policyv1.MetricDescriptorField{
		policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_NAME,
		policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_DESCRIPTION,
		policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_UNIT,
	}

	for _, field := range fields {
		t.Run(field.String(), func(t *testing.T) {
			m := pmetric.NewMetric()
			m.SetEmptyGauge()
			ctx := instrumentContext(m)
			target := descriptorTarget(field)

			val, exists := mustExtract(t, target)(ctx)
			assert.False(t, exists, "unset value must report exists=false")
			assert.Nil(t, val, "unset value must return nil so value predicates do not match")

			// exists is false ...
			existsPol := mustDropPolicy(t, "exists-"+field.String(), target, &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}}, false)
			assert.Equal(t, googlepolicy.FilterNoMatch, existsPol.FilterMetric(ctx))

			// ... which makes `exists` + negate the "field is unset" selector.
			negatedPol := mustDropPolicy(t, "not-exists-"+field.String(), target, &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}}, true)
			assert.Equal(t, googlepolicy.FilterDrop, negatedPol.FilterMetric(ctx))

			// Value predicates must NOT match an unset field.
			equalsPol := mustDropPolicy(t, "equals-empty-"+field.String(), target, equalsString(""), false)
			assert.Equal(t, googlepolicy.FilterNoMatch, equalsPol.FilterMetric(ctx))

			globEmptyPol := mustDropPolicy(t, "glob-empty-"+field.String(), target, &policyv1.Predicate{Kind: &policyv1.Predicate_Glob{Glob: ""}}, false)
			assert.Equal(t, googlepolicy.FilterNoMatch, globEmptyPol.FilterMetric(ctx))

			globWildPol := mustDropPolicy(t, "glob-wild-"+field.String(), target, &policyv1.Predicate{Kind: &policyv1.Predicate_Glob{Glob: "*"}}, false)
			assert.Equal(t, googlepolicy.FilterNoMatch, globWildPol.FilterMetric(ctx))
		})
	}
}

// TestMetricTypeAbsentOnUntypedInstrument pins the three consequences of
// METRIC_DESCRIPTOR_FIELD_TYPE reporting exists=false on a
// pmetric.MetricTypeEmpty instrument while still rendering the string
// "UNSPECIFIED": `exists` is false, `equals: {string_value: "UNSPECIFIED"}`
// still matches, and `exists` + negate is therefore the selector for "untyped
// instrument".
func TestMetricTypeAbsentOnUntypedInstrument(t *testing.T) {
	target := descriptorTarget(policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_TYPE)

	untyped := pmetric.NewMetric()
	untyped.SetName("no.type.set")
	require.Equal(t, pmetric.MetricTypeEmpty, untyped.Type())
	untypedCtx := instrumentContext(untyped)

	typed := pmetric.NewMetric()
	typed.SetName("has.a.type")
	typed.SetEmptyGauge()
	typedCtx := instrumentContext(typed)

	t.Run("value is rendered but reported absent", func(t *testing.T) {
		val, exists := mustExtract(t, target)(untypedCtx)
		assert.False(t, exists)
		assert.Equal(t, "UNSPECIFIED", val)
	})

	t.Run("exists reports false", func(t *testing.T) {
		pol := mustDropPolicy(t, "type-exists", target, &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}}, false)
		assert.Equal(t, googlepolicy.FilterNoMatch, pol.FilterMetric(untypedCtx))
		// A typed instrument does satisfy the same selector.
		assert.Equal(t, googlepolicy.FilterDrop, pol.FilterMetric(typedCtx))
	})

	t.Run("equals UNSPECIFIED still matches", func(t *testing.T) {
		pol := mustDropPolicy(t, "type-equals-unspecified", target, equalsString("UNSPECIFIED"), false)
		assert.Equal(t, googlepolicy.FilterDrop, pol.FilterMetric(untypedCtx))
		assert.Equal(t, googlepolicy.FilterNoMatch, pol.FilterMetric(typedCtx))

		containsPol := mustDropPolicy(t, "type-contains-unspecified", target, containsString("UNSPEC"), false)
		assert.Equal(t, googlepolicy.FilterDrop, containsPol.FilterMetric(untypedCtx))
	})

	t.Run("negated exists selects untyped instruments", func(t *testing.T) {
		pol := mustDropPolicy(t, "type-not-exists", target, &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}}, true)
		assert.Equal(t, googlepolicy.FilterDrop, pol.FilterMetric(untypedCtx))
		assert.Equal(t, googlepolicy.FilterNoMatch, pol.FilterMetric(typedCtx))
	})
}

// TestAggregationTemporalityAbsentWhenUnspecified is the
// AGGREGATION_TEMPORALITY counterpart of
// TestMetricTypeAbsentOnUntypedInstrument. Unlike TYPE, this extractor returns
// a literal nil value, so nothing matches the "UNSPECIFIED" spelling and
// `exists` + negate is the only way to select it.
func TestAggregationTemporalityAbsentWhenUnspecified(t *testing.T) {
	target := descriptorTarget(policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_AGGREGATION_TEMPORALITY)

	unspecified := pmetric.NewMetric()
	unspecified.SetName("gauge.no.temporality")
	unspecified.SetEmptyGauge()
	unspecifiedCtx := instrumentContext(unspecified)

	delta := pmetric.NewMetric()
	delta.SetName("delta.sum")
	delta.SetEmptySum().SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
	deltaCtx := instrumentContext(delta)

	t.Run("value is nil and reported absent", func(t *testing.T) {
		val, exists := mustExtract(t, target)(unspecifiedCtx)
		assert.False(t, exists)
		assert.Nil(t, val)
	})

	t.Run("exists reports false", func(t *testing.T) {
		pol := mustDropPolicy(t, "temporality-exists", target, &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}}, false)
		assert.Equal(t, googlepolicy.FilterNoMatch, pol.FilterMetric(unspecifiedCtx))
		assert.Equal(t, googlepolicy.FilterDrop, pol.FilterMetric(deltaCtx))
	})

	t.Run("no value predicate matches the absent field", func(t *testing.T) {
		predicates := map[string]*policyv1.Predicate{
			"equals UNSPECIFIED": equalsString("UNSPECIFIED"),
			"equals empty":       equalsString(""),
			"glob anything":      {Kind: &policyv1.Predicate_Glob{Glob: "*"}},
			"contains empty":     containsString(""),
		}
		for name, predicate := range predicates {
			pol := mustDropPolicy(t, "temporality-"+name, target, predicate, false)
			assert.Equal(t, googlepolicy.FilterNoMatch, pol.FilterMetric(unspecifiedCtx), name)
		}
	})

	t.Run("negated exists selects instruments without a temporality", func(t *testing.T) {
		pol := mustDropPolicy(t, "temporality-not-exists", target, &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}}, true)
		assert.Equal(t, googlepolicy.FilterDrop, pol.FilterMetric(unspecifiedCtx))
		assert.Equal(t, googlepolicy.FilterNoMatch, pol.FilterMetric(deltaCtx))
	})
}

// TestIsMonotonicAbsentForNonSumInstruments pins the policy-level consequences
// of IS_MONOTONIC being defined only for sums: every other instrument type
// reports the field as genuinely absent (a nil value), so no value predicate
// matches and `exists` + negate is the "not a sum" selector.
func TestIsMonotonicAbsentForNonSumInstruments(t *testing.T) {
	target := descriptorTarget(policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_IS_MONOTONIC)

	nonSums := []struct {
		name  string
		setup func(pmetric.Metric)
	}{
		{name: "Gauge", setup: func(m pmetric.Metric) { m.SetEmptyGauge() }},
		{name: "Histogram", setup: func(m pmetric.Metric) { m.SetEmptyHistogram() }},
		{name: "ExponentialHistogram", setup: func(m pmetric.Metric) { m.SetEmptyExponentialHistogram() }},
		{name: "Summary", setup: func(m pmetric.Metric) { m.SetEmptySummary() }},
		{name: "Empty", setup: func(pmetric.Metric) {}},
	}

	for _, tt := range nonSums {
		t.Run(tt.name, func(t *testing.T) {
			m := pmetric.NewMetric()
			m.SetName("some.metric")
			tt.setup(m)
			ctx := instrumentContext(m)

			val, exists := mustExtract(t, target)(ctx)
			assert.False(t, exists)
			assert.Nil(t, val)

			existsPol := mustDropPolicy(t, "monotonic-exists-"+tt.name, target, &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}}, false)
			assert.Equal(t, googlepolicy.FilterNoMatch, existsPol.FilterMetric(ctx))

			// Absent means absent: neither `false` nor `true` matches.
			for _, want := range []bool{true, false} {
				pol := mustDropPolicy(t, "monotonic-equals-"+tt.name, target, equalsBool(want), false)
				assert.Equal(t, googlepolicy.FilterNoMatch, pol.FilterMetric(ctx))
			}

			negatedPol := mustDropPolicy(t, "monotonic-not-exists-"+tt.name, target, &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}}, true)
			assert.Equal(t, googlepolicy.FilterDrop, negatedPol.FilterMetric(ctx))
		})
	}

	t.Run("Sum", func(t *testing.T) {
		for _, monotonic := range []bool{true, false} {
			m := pmetric.NewMetric()
			m.SetName("some.sum")
			m.SetEmptySum().SetIsMonotonic(monotonic)
			ctx := instrumentContext(m)

			val, exists := mustExtract(t, target)(ctx)
			assert.True(t, exists)
			assert.Equal(t, monotonic, val)

			pol := mustDropPolicy(t, "sum-monotonic", target, equalsBool(monotonic), false)
			assert.Equal(t, googlepolicy.FilterDrop, pol.FilterMetric(ctx))
		}
	})
}

// selectorCase names one selector of every supported MetricFieldSelector shape,
// so the zero-value tests below can prove that none of them panics.
type selectorCase struct {
	name   string
	target *policyv1.MetricFieldSelector
	// wantValue is nil for every selector that guards on a zero-valued pdata
	// handle. SCOPE_FIELD_SCHEMA_URL is the one exception: the schema URL is
	// carried as a plain string on MetricContext, so there is no handle to
	// test and it reads as present-but-empty. `exists` is false either way.
	wantValue any
}

func allSelectors() []selectorCase {
	return []selectorCase{
		{name: "descriptor name", target: descriptorTarget(policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_NAME)},
		{name: "descriptor description", target: descriptorTarget(policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_DESCRIPTION)},
		{name: "descriptor unit", target: descriptorTarget(policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_UNIT)},
		{name: "descriptor type", target: descriptorTarget(policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_TYPE)},
		{name: "descriptor aggregation temporality", target: descriptorTarget(policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_AGGREGATION_TEMPORALITY)},
		{name: "descriptor is monotonic", target: descriptorTarget(policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_IS_MONOTONIC)},
		{name: "datapoint attribute", target: datapointTarget("http.method")},
		{name: "resource attribute", target: resourceTarget("cloud.zone")},
		{name: "scope attribute", target: scopeAttrTarget("scope.tag")},
		{name: "scope name", target: scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_NAME)},
		{name: "scope version", target: scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_VERSION)},
		{name: "scope schema url", target: scopeFieldTarget(policyv1.ScopeField_SCOPE_FIELD_SCHEMA_URL)},
	}
}

// TestEmptyContextFields drives every selector against a zero-valued
// MetricContext, where Metric, DatapointAttributes, Resource and Scope are all
// unset pdata handles. Each extractor must report the target as absent rather
// than dereferencing a nil pdata struct and panicking.
func TestEmptyContextFields(t *testing.T) {
	for _, tt := range allSelectors() {
		t.Run(tt.name, func(t *testing.T) {
			val, exists := mustExtract(t, tt.target)(googlepolicy.MetricContext{})
			assert.False(t, exists)
			assert.Equal(t, tt.wantValue, val)

			pol := mustDropPolicy(t, "empty-ctx-"+tt.name, tt.target, &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}}, false)
			assert.Equal(t, googlepolicy.FilterNoMatch, pol.FilterMetric(googlepolicy.MetricContext{}))
		})
	}
}

// TestZeroValueMetricInPopulatedContext covers the descriptor-field guards
// specifically: a MetricContext whose resource and scope are populated but
// whose Metric is the zero pmetric.Metric{} must not panic for any descriptor
// selector, because ctx.Metric.Name() / .Type() would otherwise dereference a
// nil pdata struct.
func TestZeroValueMetricInPopulatedContext(t *testing.T) {
	_, scope, res := newTestMetricBundle()

	descriptorFields := []policyv1.MetricDescriptorField{
		policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_NAME,
		policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_DESCRIPTION,
		policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_UNIT,
		policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_TYPE,
		policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_AGGREGATION_TEMPORALITY,
		policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_IS_MONOTONIC,
	}

	ctx := googlepolicy.MetricContext{
		Metric:            pmetric.Metric{},
		Resource:          res.Resource(),
		Scope:             scope.Scope(),
		ResourceSchemaURL: res.SchemaUrl(),
		ScopeSchemaURL:    scope.SchemaUrl(),
	}

	predicates := []struct {
		name      string
		predicate *policyv1.Predicate
	}{
		{name: "exists", predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Existence{}}},
		{name: "equals", predicate: equalsString("")},
		{name: "glob", predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Glob{Glob: "*"}}},
		{name: "contains", predicate: containsString("")},
		{name: "gte", predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_InclusiveMinimum{InclusiveMinimum: &policyv1.NumericValue{Kind: &policyv1.NumericValue_IntValue{IntValue: 0}}}}},
	}

	for _, field := range descriptorFields {
		t.Run(field.String(), func(t *testing.T) {
			target := descriptorTarget(field)

			require.NotPanics(t, func() {
				val, exists := mustExtract(t, target)(ctx)
				assert.False(t, exists)
				assert.Nil(t, val)
			})

			// Every predicate family must survive the zero instrument too.
			for _, p := range predicates {
				pol := mustDropPolicy(t, "zero-metric-"+field.String()+"-"+p.name, target, p.predicate, false)
				require.NotPanics(t, func() {
					assert.Equal(t, googlepolicy.FilterNoMatch, pol.FilterMetric(ctx), p.name)
				})
			}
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
			"type":             "metric_filter",
			"id":               "unknown-top-field-metric-policy",
			"action":           "ACTION_DROP",
			"future_top_field": "unexpected_server_metadata",
			"matchers": []any{
				map[string]any{
					"target":    map[string]any{"descriptor_field": "METRIC_DESCRIPTOR_FIELD_NAME"},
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
			"type":   "metric_filter",
			"id":     "unknown-nested-field-metric-policy",
			"action": "ACTION_DROP",
			"matchers": []any{
				map[string]any{
					"target":              map[string]any{"descriptor_field": "METRIC_DESCRIPTOR_FIELD_NAME"},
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
			"unknown-wire-metric-policy",
			descriptorTarget(policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_NAME),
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
// only reason a MetricFilterPolicy delivered over xDS reaches this package:
// the wire message carries no policy type of its own, so the registry has to
// recognise it by descriptor.
func TestDriverRoutesItsProto(t *testing.T) {
	protoName := (&policyv1.MetricFilterPolicy{}).ProtoReflect().Descriptor().FullName()

	got, ok := googlepolicy.PolicyTypeForProto(protoName)
	require.True(t, ok, "no policy type is registered for %s, so metric filter policies cannot be routed", protoName)
	assert.Equal(t, PolicyType, got)
}

func TestFilterMetric_DuplicateOTLPKeys(t *testing.T) {
	unmarshalMetric := func(t *testing.T, rawJSON string) googlepolicy.MetricContext {
		t.Helper()
		var u pmetric.JSONUnmarshaler
		md, err := u.UnmarshalMetrics([]byte(rawJSON))
		require.NoError(t, err)
		rm := md.ResourceMetrics().At(0)
		sm := rm.ScopeMetrics().At(0)
		return metricContext(sm.Metrics().At(0), sm, rm)
	}

	dropDP, err := NewPolicyFromProto(&policyv1.MetricFilterPolicy{
		Id:     "drop-dp",
		Action: policyv1.Action_ACTION_DROP.Enum(),
		Matchers: []*policyv1.MetricMatcher{{
			Target: &policyv1.MetricFieldSelector{
				Target: &policyv1.MetricFieldSelector_DataPointAttributePath{
					DataPointAttributePath: &policyv1.AttributePath{Segments: []string{"dup_dp"}},
				},
			},
			Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
				Equality: &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: "drop_val"}},
			}},
		}},
	})
	require.NoError(t, err)

	dropKV, err := NewPolicyFromProto(&policyv1.MetricFilterPolicy{
		Id:     "drop-kv",
		Action: policyv1.Action_ACTION_DROP.Enum(),
		Matchers: []*policyv1.MetricMatcher{{
			Target: &policyv1.MetricFieldSelector{
				Target: &policyv1.MetricFieldSelector_DataPointAttributePath{
					DataPointAttributePath: &policyv1.AttributePath{Segments: []string{"dup_kv", "inner"}},
				},
			},
			Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
				Equality: &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: "drop_val"}},
			}},
		}},
	})
	require.NoError(t, err)

	dropRes, err := NewPolicyFromProto(&policyv1.MetricFilterPolicy{
		Id:     "drop-res",
		Action: policyv1.Action_ACTION_DROP.Enum(),
		Matchers: []*policyv1.MetricMatcher{{
			Target: &policyv1.MetricFieldSelector{
				Target: &policyv1.MetricFieldSelector_ResourceAttributePath{
					ResourceAttributePath: &policyv1.AttributePath{Segments: []string{"service.name"}},
				},
			},
			Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
				Equality: &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: "evil-svc"}},
			}},
		}},
	})
	require.NoError(t, err)

	safeThenDrop := unmarshalMetric(t, `{"resourceMetrics":[{"resource":{"attributes":[
		{"key":"service.name","value":{"stringValue":"safe-svc"}},
		{"key":"service.name","value":{"stringValue":"evil-svc"}}
	]},"scopeMetrics":[{"metrics":[{"name":"m","gauge":{"dataPoints":[{"asDouble":1,"attributes":[
		{"key":"dup_dp","value":{"stringValue":"safe_val"}},
		{"key":"dup_dp","value":{"stringValue":"drop_val"}},
		{"key":"dup_kv","value":{"kvlistValue":{"values":[
			{"key":"inner","value":{"stringValue":"safe_val"}},
			{"key":"inner","value":{"stringValue":"drop_val"}}
		]}}}
	]}]}}]}]}]}`)
	assert.Equal(t, googlepolicy.FilterDrop, dropDP.FilterMetric(safeThenDrop))
	assert.Equal(t, googlepolicy.FilterDrop, dropKV.FilterMetric(safeThenDrop))
	assert.Equal(t, googlepolicy.FilterDrop, dropRes.FilterMetric(safeThenDrop))

	dropThenSafe := unmarshalMetric(t, `{"resourceMetrics":[{"resource":{"attributes":[
		{"key":"service.name","value":{"stringValue":"evil-svc"}},
		{"key":"service.name","value":{"stringValue":"safe-svc"}}
	]},"scopeMetrics":[{"metrics":[{"name":"m","gauge":{"dataPoints":[{"asDouble":1,"attributes":[
		{"key":"dup_dp","value":{"stringValue":"drop_val"}},
		{"key":"dup_dp","value":{"stringValue":"safe_val"}},
		{"key":"dup_kv","value":{"kvlistValue":{"values":[
			{"key":"inner","value":{"stringValue":"drop_val"}},
			{"key":"inner","value":{"stringValue":"safe_val"}}
		]}}}
	]}]}}]}]}]}`)
	assert.Equal(t, googlepolicy.FilterNoMatch, dropDP.FilterMetric(dropThenSafe))
	assert.Equal(t, googlepolicy.FilterNoMatch, dropKV.FilterMetric(dropThenSafe))
	assert.Equal(t, googlepolicy.FilterNoMatch, dropRes.FilterMetric(dropThenSafe))
}
