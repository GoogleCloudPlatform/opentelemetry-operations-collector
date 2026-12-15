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
	"context"
	"testing"
	"time"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pipeline"
	"go.opentelemetry.io/collector/processor/processortest"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/event"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/logfilter"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/logtransform"
	"google.golang.org/protobuf/proto"
)

func TestProcessTraces_NilEngine(t *testing.T) {
	p := newGooglePolicyProcessor(&Config{}, zap.NewNop())
	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()

	out, err := p.processTraces(context.Background(), td)
	require.NoError(t, err)
	assert.Equal(t, td, out)
}

func TestProcessMetrics_NilEngine(t *testing.T) {
	p := newGooglePolicyProcessor(&Config{}, zap.NewNop())
	md := pmetric.NewMetrics()
	rm := md.ResourceMetrics().AppendEmpty()
	rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()

	out, err := p.processMetrics(context.Background(), md)
	require.NoError(t, err)
	assert.Equal(t, md, out)
}

func TestProcessLogs_NilEngine(t *testing.T) {
	p := newGooglePolicyProcessor(&Config{}, zap.NewNop())
	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()

	out, err := p.processLogs(context.Background(), ld)
	require.NoError(t, err)
	assert.Equal(t, ld, out)
}

func TestProcessLogs_WithActivePolicy(t *testing.T) {
	dropPolicy := mustPolicy(t, &policyv1.LogFilterPolicy{
		Id:     "drop-secret-logs",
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
						Kind: &policyv1.Value_StringValue{StringValue: "secret message"},
					},
				}},
			},
		},
	})

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-1",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"drop-secret-logs": {
				PolicyObj: dropPolicy,
			},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	defer googlepolicy.SetActivePolicySet(nil)

	p := newGooglePolicyProcessor(&Config{}, zap.NewNop())
	require.NoError(t, p.start(context.Background(), componenttest.NewNopHost()))
	defer func() { _ = p.shutdown(context.Background()) }()

	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	sl := rl.ScopeLogs().AppendEmpty()

	lr1 := sl.LogRecords().AppendEmpty()
	lr1.Body().SetStr("public message")

	lr2 := sl.LogRecords().AppendEmpty()
	lr2.Body().SetStr("secret message")

	out, err := p.processLogs(context.Background(), ld)
	require.NoError(t, err)

	require.Equal(t, 1, out.ResourceLogs().Len())
	require.Equal(t, 1, out.ResourceLogs().At(0).ScopeLogs().Len())
	records := out.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
	require.Equal(t, 1, records.Len())
	assert.Equal(t, "public message", records.At(0).Body().AsString())
}

func TestProcessMetrics_WithActivePolicy(t *testing.T) {
	dropPolicy := mustPolicy(t, &policyv1.MetricFilterPolicy{
		Id:     "drop-internal-metric",
		Action: policyv1.Action_ACTION_DROP.Enum(),
		Matchers: []*policyv1.MetricMatcher{
			{
				Target: &policyv1.MetricFieldSelector{
					Target: &policyv1.MetricFieldSelector_DescriptorField{
						DescriptorField: policyv1.MetricDescriptorField_METRIC_DESCRIPTOR_FIELD_NAME,
					},
				},
				Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
					Equality: &policyv1.Value{
						Kind: &policyv1.Value_StringValue{StringValue: "internal.heartbeat"},
					},
				}},
			},
		},
	})

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-metrics-1",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"drop-internal-metric": {
				PolicyObj: dropPolicy,
			},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	defer googlepolicy.SetActivePolicySet(nil)

	p := newGooglePolicyProcessor(&Config{}, zap.NewNop())
	require.NoError(t, p.start(context.Background(), componenttest.NewNopHost()))
	defer func() { _ = p.shutdown(context.Background()) }()

	md := pmetric.NewMetrics()
	rm := md.ResourceMetrics().AppendEmpty()
	sm := rm.ScopeMetrics().AppendEmpty()

	m1 := sm.Metrics().AppendEmpty()
	m1.SetName("user.requests")
	m1.SetEmptyGauge().DataPoints().AppendEmpty()

	m2 := sm.Metrics().AppendEmpty()
	m2.SetName("internal.heartbeat")
	m2.SetEmptyGauge().DataPoints().AppendEmpty()

	out, err := p.processMetrics(context.Background(), md)
	require.NoError(t, err)

	require.Equal(t, 1, out.ResourceMetrics().Len())
	require.Equal(t, 1, out.ResourceMetrics().At(0).ScopeMetrics().Len())
	metrics := out.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics()
	require.Equal(t, 1, metrics.Len())
	assert.Equal(t, "user.requests", metrics.At(0).Name())
}

func TestProcessTraces_WithActivePolicy(t *testing.T) {
	dropPolicy := mustPolicy(t, &policyv1.TraceFilterPolicy{
		Id: "drop-healthcheck-span",
		Matchers: []*policyv1.TraceMatcher{
			{
				Target: &policyv1.TraceFieldSelector{
					Target: &policyv1.TraceFieldSelector_RecordField{
						RecordField: policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME,
					},
				},
				Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Equality{
					Equality: &policyv1.Value{
						Kind: &policyv1.Value_StringValue{StringValue: "/healthz"},
					},
				}},
			},
		},
	})

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-traces-1",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"drop-healthcheck-span": {
				PolicyObj: dropPolicy,
			},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	defer googlepolicy.SetActivePolicySet(nil)

	p := newGooglePolicyProcessor(&Config{}, zap.NewNop())
	require.NoError(t, p.start(context.Background(), componenttest.NewNopHost()))
	defer func() { _ = p.shutdown(context.Background()) }()

	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	ss := rs.ScopeSpans().AppendEmpty()

	s1 := ss.Spans().AppendEmpty()
	s1.SetName("/api/v1/checkout")

	s2 := ss.Spans().AppendEmpty()
	s2.SetName("/healthz")

	out, err := p.processTraces(context.Background(), td)
	require.NoError(t, err)

	require.Equal(t, 1, out.ResourceSpans().Len())
	require.Equal(t, 1, out.ResourceSpans().At(0).ScopeSpans().Len())
	spans := out.ResourceSpans().At(0).ScopeSpans().At(0).Spans()
	require.Equal(t, 1, spans.Len())
	assert.Equal(t, "/api/v1/checkout", spans.At(0).Name())
}

func TestProcessLogs_DynamicPolicyUpdate(t *testing.T) {
	// Start processor with empty policy set
	googlepolicy.SetActivePolicySet(nil)

	p := newGooglePolicyProcessor(&Config{}, zap.NewNop())
	require.NoError(t, p.start(context.Background(), componenttest.NewNopHost()))
	defer func() { _ = p.shutdown(context.Background()) }()

	newLog := func(body string) plog.Logs {
		ld := plog.NewLogs()
		rl := ld.ResourceLogs().AppendEmpty()
		sl := rl.ScopeLogs().AppendEmpty()
		lr := sl.LogRecords().AppendEmpty()
		lr.Body().SetStr(body)
		return ld
	}

	// 1. Initial evaluation -> not dropped
	out1, err := p.processLogs(context.Background(), newLog("test log"))
	require.NoError(t, err)
	assert.Equal(t, 1, out1.ResourceLogs().Len())

	// 2. Set new policy set that drops "test log"
	dropPolicy := mustPolicy(t, &policyv1.LogFilterPolicy{
		Id:     "drop-test-log",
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
						Kind: &policyv1.Value_StringValue{StringValue: "test log"},
					},
				}},
			},
		},
	})

	googlepolicy.SetActivePolicySet(&googlepolicy.PolicySet{
		RevisionID: "rev-update-1",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"drop-test-log": {
				PolicyObj: dropPolicy,
			},
		},
	})
	defer googlepolicy.SetActivePolicySet(nil)

	// Wait briefly for background watcher to recompile
	assert.Eventually(t, func() bool {
		out, err := p.processLogs(context.Background(), newLog("test log"))
		return err == nil && out.ResourceLogs().Len() == 0
	}, 1*time.Second, 10*time.Millisecond)
}

func TestProcessLogs_WithRealLogFilterPolicy(t *testing.T) {
	p := newGooglePolicyProcessor(&Config{}, zap.NewNop())
	require.NoError(t, p.start(context.Background(), componenttest.NewNopHost()))
	defer func() { _ = p.shutdown(context.Background()) }()

	dropPolicy, err := logfilter.NewPolicyFromProto(&policyv1.LogFilterPolicy{
		Id:     "drop-debug-logs",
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
							StringValue: "DROP_THIS_LINE",
						},
					},
				}},
			},
		},
	})
	require.NoError(t, err)

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-real-filter",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			dropPolicy.PolicyName(): {PolicyObj: dropPolicy},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	defer googlepolicy.SetActivePolicySet(nil)

	assert.Eventually(t, func() bool {
		ev := p.evaluator.Load()
		return ev != nil && len(ev.logFilterPolicies) > 0
	}, 1*time.Second, 10*time.Millisecond)

	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	sl := rl.ScopeLogs().AppendEmpty()

	lr1 := sl.LogRecords().AppendEmpty()
	lr1.Body().SetStr("DROP_THIS_LINE")

	lr2 := sl.LogRecords().AppendEmpty()
	lr2.Body().SetStr("KEEP_THIS_LINE")

	out, err := p.processLogs(context.Background(), ld)
	require.NoError(t, err)

	require.Equal(t, 1, out.ResourceLogs().Len())
	require.Equal(t, 1, out.ResourceLogs().At(0).ScopeLogs().Len())
	records := out.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
	require.Equal(t, 1, records.Len())
	assert.Equal(t, "KEEP_THIS_LINE", records.At(0).Body().AsString())
}

func TestProcessLogs_LoadFromRawJSONPolicySet(t *testing.T) {
	p := newGooglePolicyProcessor(&Config{}, zap.NewNop())
	require.NoError(t, p.start(context.Background(), componenttest.NewNopHost()))
	defer func() { _ = p.shutdown(context.Background()) }()

	rawPolicy := map[string]any{
		"type":   "log_filter",
		"id":     "drop-warn-logs",
		"action": "ACTION_DROP",
		"matchers": []any{
			map[string]any{
				"target": map[string]any{
					"record_field": "LOG_RECORD_FIELD_SEVERITY_TEXT",
				},
				"predicate": map[string]any{
					"equality": map[string]any{
						"string_value": "WARN",
					},
				},
			},
		},
	}

	ps, err := googlepolicy.MakePolicySet("rev-raw", []map[string]any{rawPolicy})
	require.NoError(t, err)
	googlepolicy.SetActivePolicySet(ps)
	defer googlepolicy.SetActivePolicySet(nil)

	assert.Eventually(t, func() bool {
		ev := p.evaluator.Load()
		return ev != nil && len(ev.logFilterPolicies) > 0
	}, 1*time.Second, 10*time.Millisecond)

	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	sl := rl.ScopeLogs().AppendEmpty()

	lWarn := sl.LogRecords().AppendEmpty()
	lWarn.SetSeverityText("WARN")

	lInfo := sl.LogRecords().AppendEmpty()
	lInfo.SetSeverityText("INFO")

	out, err := p.processLogs(context.Background(), ld)
	require.NoError(t, err)

	require.Equal(t, 1, out.ResourceLogs().Len())
	records := out.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
	require.Equal(t, 1, records.Len())
	assert.Equal(t, "INFO", records.At(0).SeverityText())
}

func TestProcessLogs_WithRealLogTransformPolicy(t *testing.T) {
	p := newGooglePolicyProcessor(&Config{}, zap.NewNop())
	require.NoError(t, p.start(context.Background(), componenttest.NewNopHost()))
	defer func() { _ = p.shutdown(context.Background()) }()

	transformPolicy, err := logtransform.NewPolicyFromProto(&policyv1.LogTransformPolicy{
		Id: "normalize-and-add-soc-tier",
		Matchers: []*policyv1.LogMatcher{
			{
				Target: &policyv1.LogFieldSelector{
					Target: &policyv1.LogFieldSelector_RecordField{
						RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_BODY,
					},
				},
				Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Containment{
					Containment: &policyv1.Value{
						Kind: &policyv1.Value_StringValue{StringValue: "security"},
					},
				}},
			},
		},
		Renamings: []*policyv1.LogRenaming{
			{
				Source: &policyv1.LogAttributeSelector{
					Target: &policyv1.LogAttributeSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"legacy_actor"}},
					},
				},
				Target: &policyv1.LogAttributeSelector{
					Target: &policyv1.LogAttributeSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"user.name"}},
					},
				},
				UpsertEnabled: proto.Bool(false),
			},
		},
		Additions: []*policyv1.LogAddition{
			{
				Target: &policyv1.LogTargetSelector{
					Target: &policyv1.LogTargetSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"soc_tier"}},
					},
				},
				Source: &policyv1.LogAddition_Value{
					Value: &policyv1.Value{
						Kind: &policyv1.Value_StringValue{StringValue: "HOT_ACTIVE_SOC"},
					},
				},
				UpsertEnabled: proto.Bool(true),
			},
		},
		Removals: []*policyv1.LogRemoval{
			{
				Target: &policyv1.LogAttributeSelector{
					Target: &policyv1.LogAttributeSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"temp_token"}},
					},
				},
			},
		},
		Redactions: []*policyv1.LogRedaction{
			{
				Target: &policyv1.LogTargetSelector{
					Target: &policyv1.LogTargetSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"user.name"}},
					},
				},
				Pattern: &policyv1.LogRedaction_Regex{Regex: `@.+`},
				Mask:    &policyv1.LogRedaction_Replacement{Replacement: "@[REDACTED]"},
			},
		},
	})
	require.NoError(t, err)

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-real-transform",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			transformPolicy.PolicyName(): {PolicyObj: transformPolicy},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	defer googlepolicy.SetActivePolicySet(nil)

	assert.Eventually(t, func() bool {
		ev := p.evaluator.Load()
		return ev != nil && len(ev.logTransformPolicies) > 0
	}, 1*time.Second, 10*time.Millisecond)

	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	sl := rl.ScopeLogs().AppendEmpty()

	lr := sl.LogRecords().AppendEmpty()
	lr.Body().SetStr("security audit line")
	lr.Attributes().PutStr("legacy_actor", "alice@example.com")
	lr.Attributes().PutStr("temp_token", "secret")

	out, err := p.processLogs(context.Background(), ld)
	require.NoError(t, err)

	require.Equal(t, 1, out.ResourceLogs().Len())
	records := out.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
	require.Equal(t, 1, records.Len())
	val, exists := records.At(0).Attributes().Get("soc_tier")
	require.True(t, exists)
	assert.Equal(t, "HOT_ACTIVE_SOC", val.AsString())
	userVal, exists := records.At(0).Attributes().Get("user.name")
	require.True(t, exists)
	assert.Equal(t, "alice@[REDACTED]", userVal.AsString())
	_, exists = records.At(0).Attributes().Get("legacy_actor")
	assert.False(t, exists)
	_, exists = records.At(0).Attributes().Get("temp_token")
	assert.False(t, exists)
}

func TestProcessor_DoubleShutdownAndReloadFailure(t *testing.T) {
	// Set a TransformationPolicy that implements none of the per-signal evaluator
	// interfaces so NewEvaluator rejects it and reloadPolicies fails.
	invalidPolicy := &nonEvaluatorPolicy{
		name: "invalid-log-policy",
	}

	googlepolicy.SetActivePolicySet(&googlepolicy.PolicySet{
		RevisionID: "rev-invalid",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"invalid-log-policy": {
				PolicyObj: invalidPolicy,
			},
		},
	})
	defer googlepolicy.SetActivePolicySet(nil)

	p := newGooglePolicyProcessor(&Config{}, zap.NewNop())
	require.NoError(t, p.start(context.Background(), componenttest.NewNopHost()))

	// Evaluator should remain nil due to compilation error
	assert.Nil(t, p.evaluator.Load())

	// Calling shutdown multiple times must not panic (Review Issue #12)
	require.NoError(t, p.shutdown(context.Background()))
	require.NoError(t, p.shutdown(context.Background()))
}

func TestProcessor_WatcherChannelClosed(t *testing.T) {
	p := newGooglePolicyProcessor(&Config{}, zap.NewNop())
	p.stopCh = make(chan struct{})
	ch := make(chan struct{})
	p.watcherCh = ch

	p.wg.Add(1)
	go p.watchPolicies()

	// Closing watcherCh directly should cause watchPolicies goroutine to exit cleanly
	close(ch)
	p.wg.Wait()
}

func TestReloadPolicies_RecordsPolicyEvaluateErrorEventForFailedPoliciesWithClass(t *testing.T) {
	core, recorded := observer.New(zapcore.InfoLevel)
	logger := zap.New(core)

	ps, err := googlepolicy.MakePolicySet("rev-proc-failed", []map[string]any{
		{
			"type":   "log_filter",
			"id":     "invalid-log-filter",
			"action": "ACTION_DROP",
			// missing matchers -> ErrPolicyFailedValidation, class: transformation
		},
		{
			"type": "unknown_policy_type",
			"id":   "unknown-policy",
		},
	})
	require.Error(t, err)
	require.NotNil(t, ps)
	ps.PolicySetID = "projects/my-project/locations/us-central1/policySets/my-policy-set"

	googlepolicy.SetActivePolicySet(ps)
	defer googlepolicy.SetActivePolicySet(nil)

	p := newGooglePolicyProcessor(&Config{}, logger)
	require.NoError(t, p.start(context.Background(), componenttest.NewNopHost()))
	defer func() { _ = p.shutdown(context.Background()) }()

	entries := recorded.FilterField(zap.String("event.name", event.PolicyEvaluateErrorEventName)).All()
	require.Len(t, entries, 2)

	assert.Equal(t, map[string]any{
		"event.name":                 event.PolicyEvaluateErrorEventName,
		"gcp.policy.id":              "invalid-log-filter",
		"gcp.policy.set.id":          "projects/my-project/locations/us-central1/policySets/my-policy-set",
		"gcp.policy.set.revision.id": "rev-proc-failed",
		"error.type":                 "policy_failed_validation",
		"gcp.policy.class":           "transformation",
	}, entries[0].ContextMap())

	assert.Equal(t, map[string]any{
		"event.name":                 event.PolicyEvaluateErrorEventName,
		"gcp.policy.id":              "unknown-policy",
		"gcp.policy.set.id":          "projects/my-project/locations/us-central1/policySets/my-policy-set",
		"gcp.policy.set.revision.id": "rev-proc-failed",
		"error.type":                 "policy_type_not_found",
	}, entries[1].ContextMap())
}

func TestProcessTraces_WithTraceTransformPolicy(t *testing.T) {
	transformPolicy := mustPolicy(t, &policyv1.TraceTransformPolicy{
		Id: "redact-http-url",
		Redactions: []*policyv1.TraceRedaction{
			{
				Target: &policyv1.TraceTargetSelector{
					Target: &policyv1.TraceTargetSelector_SpanAttributePath{
						SpanAttributePath: &policyv1.AttributePath{Segments: []string{"http.url"}},
					},
				},
				Pattern: &policyv1.TraceRedaction_Regex{Regex: `\?.*$`},
				Mask:    &policyv1.TraceRedaction_Replacement{Replacement: "?[REDACTED]"},
			},
		},
	})

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-trace-transform-1",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			transformPolicy.PolicyName(): {PolicyObj: transformPolicy},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	defer googlepolicy.SetActivePolicySet(nil)

	p := newGooglePolicyProcessor(&Config{}, zap.NewNop())
	require.NoError(t, p.start(context.Background(), componenttest.NewNopHost()))
	defer func() { _ = p.shutdown(context.Background()) }()

	td := ptrace.NewTraces()
	span := td.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	span.SetName("GET /checkout")
	span.Attributes().PutStr("http.url", "https://example.com/checkout?token=secret")

	out, err := p.processTraces(context.Background(), td)
	require.NoError(t, err)
	require.Equal(t, 1, out.ResourceSpans().Len())
	got := out.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0)
	u, ok := got.Attributes().Get("http.url")
	require.True(t, ok)
	assert.Equal(t, "https://example.com/checkout?[REDACTED]", u.Str())
}

func TestProcessor_RegistersActivePipeline(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()
	ctx := context.Background()

	cases := []struct {
		name   string
		signal pipeline.Signal
		wantID string
		create func(pipeline.ID) (component.Component, error)
	}{
		{
			name:   "logs",
			signal: pipeline.SignalLogs,
			wantID: googlepolicy.CanonicalPipelineID(googlepolicy.SignalLogs),
			create: func(pid pipeline.ID) (component.Component, error) {
				set := processortest.NewNopSettings(factory.Type())
				set.PipelineID = pid
				return factory.CreateLogs(ctx, set, cfg, consumertest.NewNop())
			},
		},
		{
			name:   "metrics",
			signal: pipeline.SignalMetrics,
			wantID: googlepolicy.CanonicalPipelineID(googlepolicy.SignalMetrics),
			create: func(pid pipeline.ID) (component.Component, error) {
				set := processortest.NewNopSettings(factory.Type())
				set.PipelineID = pid
				return factory.CreateMetrics(ctx, set, cfg, consumertest.NewNop())
			},
		},
		{
			name:   "traces",
			signal: pipeline.SignalTraces,
			wantID: googlepolicy.CanonicalPipelineID(googlepolicy.SignalTraces),
			create: func(pid pipeline.ID) (component.Component, error) {
				set := processortest.NewNopSettings(factory.Type())
				set.PipelineID = pid
				return factory.CreateTraces(ctx, set, cfg, consumertest.NewNop())
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pid := pipeline.NewIDWithName(tc.signal, googlepolicy.CanonicalPipelineName)
			require.False(t, googlepolicy.HasActiveProcessor(tc.wantID))

			p1, err := tc.create(pid)
			require.NoError(t, err)
			t.Cleanup(func() { _ = p1.Shutdown(ctx) })
			p2, err := tc.create(pid)
			require.NoError(t, err)
			t.Cleanup(func() { _ = p2.Shutdown(ctx) })

			// Shutdown before Start must not affect registration state.
			require.NoError(t, p1.Shutdown(ctx))
			assert.False(t, googlepolicy.HasActiveProcessor(tc.wantID))

			require.NoError(t, p1.Start(ctx, componenttest.NewNopHost()))
			require.NoError(t, p2.Start(ctx, componenttest.NewNopHost()))
			assert.True(t, googlepolicy.HasActiveProcessor(tc.wantID))

			// Double shutdown of p1 must not drop p2's registration.
			require.NoError(t, p1.Shutdown(ctx))
			require.NoError(t, p1.Shutdown(ctx))
			assert.True(t, googlepolicy.HasActiveProcessor(tc.wantID))

			// Stopping p2 clears the pipeline, and restarting p1 registers it again.
			require.NoError(t, p2.Shutdown(ctx))
			assert.False(t, googlepolicy.HasActiveProcessor(tc.wantID))

			require.NoError(t, p1.Start(ctx, componenttest.NewNopHost()))
			assert.True(t, googlepolicy.HasActiveProcessor(tc.wantID))
			require.NoError(t, p1.Shutdown(ctx))
			assert.False(t, googlepolicy.HasActiveProcessor(tc.wantID))
		})
	}

	t.Run("empty_pipeline_id_ignored", func(t *testing.T) {
		p, err := factory.CreateLogs(ctx, processortest.NewNopSettings(factory.Type()), cfg, consumertest.NewNop())
		require.NoError(t, err)
		require.NoError(t, p.Start(ctx, componenttest.NewNopHost()))
		assert.False(t, googlepolicy.HasActiveProcessor(""))
		require.NoError(t, p.Shutdown(ctx))
	})
}
