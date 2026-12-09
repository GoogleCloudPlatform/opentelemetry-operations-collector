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

package preview

import (
	"testing"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
	xdsv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/xds/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/plog"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

func mustAny(t *testing.T, m proto.Message) *anypb.Any {
	t.Helper()
	a, err := anypb.New(m)
	require.NoError(t, err)
	return a
}

func buildTestTelemetryCollector(t *testing.T) *xdsv1.TelemetryCollector {
	t.Helper()

	dropDebug := &policyv1.LogFilterPolicy{
		Id:     "a-drop-debug",
		Action: policyv1.Action_ACTION_DROP.Enum(),
		Matchers: []*policyv1.LogMatcher{
			{
				Target: &policyv1.LogFieldSelector{
					Target: &policyv1.LogFieldSelector_RecordField{
						RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_SEVERITY_TEXT,
					},
				},
				Predicate: &policyv1.Predicate{
					Kind: &policyv1.Predicate_Glob{Glob: "DEBUG"},
				},
			},
		},
	}

	keepCheckout := &policyv1.LogFilterPolicy{
		Id:     "b-keep-checkout",
		Action: policyv1.Action_ACTION_KEEP.Enum(),
		Matchers: []*policyv1.LogMatcher{
			{
				Target: &policyv1.LogFieldSelector{
					Target: &policyv1.LogFieldSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"service"}},
					},
				},
				Predicate: &policyv1.Predicate{
					Kind: &policyv1.Predicate_Glob{Glob: "checkout"},
				},
			},
		},
	}

	transformPolicy := &policyv1.LogTransformPolicy{
		Id: "c-normalize",
		Matchers: []*policyv1.LogMatcher{
			{
				Target: &policyv1.LogFieldSelector{
					Target: &policyv1.LogFieldSelector_RecordField{
						RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_SEVERITY_TEXT,
					},
				},
				Predicate: &policyv1.Predicate{
					Kind: &policyv1.Predicate_Glob{Glob: "INFO"},
				},
			},
		},
		Renamings: []*policyv1.LogRenaming{
			{
				Source: &policyv1.LogAttributeSelector{
					Target: &policyv1.LogAttributeSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"old_key"}},
					},
				},
				Target: &policyv1.LogAttributeSelector{
					Target: &policyv1.LogAttributeSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"new_key"}},
					},
				},
			},
			{
				Source: &policyv1.LogAttributeSelector{
					Target: &policyv1.LogAttributeSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"missing_src"}},
					},
				},
				Target: &policyv1.LogAttributeSelector{
					Target: &policyv1.LogAttributeSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"unused_dst"}},
					},
				},
			},
		},
		Additions: []*policyv1.LogAddition{
			{
				Target: &policyv1.LogTargetSelector{
					Target: &policyv1.LogTargetSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"env"}},
					},
				},
				Source: &policyv1.LogAddition_Value{
					Value: &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: "prod"}},
				},
			},
			{
				Target: &policyv1.LogTargetSelector{
					Target: &policyv1.LogTargetSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"region"}},
					},
				},
				Source: &policyv1.LogAddition_Value{
					Value: &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: "us-central1"}},
				},
			},
		},
		Removals: []*policyv1.LogRemoval{
			{
				Target: &policyv1.LogAttributeSelector{
					Target: &policyv1.LogAttributeSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"absent_attr"}},
					},
				},
			},
		},
		Redactions: []*policyv1.LogRedaction{
			{
				Target: &policyv1.LogTargetSelector{
					Target: &policyv1.LogTargetSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"secret"}},
					},
				},
			},
		},
	}

	return &xdsv1.TelemetryCollector{
		PolicySetRevision: "rev-1",
		Policies: []*anypb.Any{
			mustAny(t, dropDebug),
			mustAny(t, keepCheckout),
			mustAny(t, transformPolicy),
		},
	}
}

func buildTestLogs() plog.Logs {
	ld := plog.NewLogs()

	// Resource 0: Scope 0 has 1 DEBUG log (dropped -> scope & resource pruned).
	rl0 := ld.ResourceLogs().AppendEmpty()
	sl0 := rl0.ScopeLogs().AppendEmpty()
	lr0 := sl0.LogRecords().AppendEmpty()
	lr0.SetSeverityText("DEBUG")
	lr0.Body().SetStr("drop me")

	// Resource 1: Scope 0 has 1 DEBUG log with service=checkout (kept via ACTION_KEEP override)
	// and 1 INFO log (transformed).
	rl1 := ld.ResourceLogs().AppendEmpty()
	sl1 := rl1.ScopeLogs().AppendEmpty()

	lr1 := sl1.LogRecords().AppendEmpty()
	lr1.SetSeverityText("DEBUG")
	lr1.Attributes().PutStr("service", "checkout")
	lr1.Body().SetStr("keep me")

	lr2 := sl1.LogRecords().AppendEmpty()
	lr2.SetSeverityText("INFO")
	lr2.Attributes().PutStr("old_key", "val")
	lr2.Attributes().PutStr("env", "staging") // upsert=false should skip
	lr2.Attributes().PutStr("secret", "top-secret")
	lr2.Body().SetStr("transform me")

	return ld
}

func assertPreviewResults(t *testing.T, outLogs plog.Logs, audit *AuditTrail) {
	t.Helper()

	// Output LogsData should have pruned Resource 0, leaving only Resource 1 -> Scope 0 -> [lr1, lr2].
	require.Equal(t, 1, outLogs.ResourceLogs().Len())
	require.Equal(t, 1, outLogs.ResourceLogs().At(0).ScopeLogs().Len())
	require.Equal(t, 2, outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().Len())

	// AuditTrail has 2 resources matching input.
	require.Len(t, audit.Resources, 2)

	// Resource 0: pruned=true, Scope 0: pruned=true, Log 0: dropped.
	assert.True(t, audit.Resources[0].Pruned)
	require.Len(t, audit.Resources[0].Scopes, 1)
	assert.True(t, audit.Resources[0].Scopes[0].Pruned)
	require.Len(t, audit.Resources[0].Scopes[0].Logs, 1)
	droppedLog := audit.Resources[0].Scopes[0].Logs[0]
	assert.Equal(t, "dropped", droppedLog.Outcome)
	assert.Nil(t, droppedLog.OutputLocation)
	require.NotNil(t, droppedLog.FilterPass1)
	assert.Equal(t, "drop", droppedLog.FilterPass1.Decision)
	assert.Len(t, droppedLog.FilterPass1.MatchedPolicies, 1)

	// Resource 1: pruned=false, Scope 0: pruned=false.
	assert.False(t, audit.Resources[1].Pruned)
	require.Len(t, audit.Resources[1].Scopes, 1)
	assert.False(t, audit.Resources[1].Scopes[0].Pruned)
	require.Len(t, audit.Resources[1].Scopes[0].Logs, 2)

	// Log 0 in Resource 1: kept via ACTION_KEEP overriding ACTION_DROP.
	keptLog := audit.Resources[1].Scopes[0].Logs[0]
	assert.Equal(t, "kept", keptLog.Outcome)
	assert.Equal(t, &OutputLocation{ResourceIndex: 0, ScopeIndex: 0, LogIndex: 0}, keptLog.OutputLocation)
	require.NotNil(t, keptLog.FilterPass1)
	assert.Equal(t, "keep", keptLog.FilterPass1.Decision)
	assert.Len(t, keptLog.FilterPass1.MatchedPolicies, 2)

	// Log 1 in Resource 1: transformed, per-step audit recorded.
	txLog := audit.Resources[1].Scopes[0].Logs[1]
	assert.Equal(t, "transformed", txLog.Outcome)
	assert.Equal(t, &OutputLocation{ResourceIndex: 0, ScopeIndex: 0, LogIndex: 1}, txLog.OutputLocation)
	require.Len(t, txLog.Transforms, 1)
	tx := txLog.Transforms[0]
	assert.Equal(t, "c-normalize", tx.PolicyID)

	require.Len(t, tx.Rename, 2)
	assert.True(t, tx.Rename[0].Applied)
	assert.Equal(t, "renamed", tx.Rename[0].Reason)
	assert.False(t, tx.Rename[1].Applied)
	assert.Equal(t, "source_absent", tx.Rename[1].Reason)

	require.Len(t, tx.Add, 2)
	assert.False(t, tx.Add[0].Applied)
	assert.Equal(t, "target_exists_no_upsert", tx.Add[0].Reason)
	assert.True(t, tx.Add[1].Applied)
	assert.Equal(t, "added", tx.Add[1].Reason)

	require.Len(t, tx.Remove, 1)
	assert.False(t, tx.Remove[0].Applied)
	assert.Equal(t, "target_absent", tx.Remove[0].Reason)

	require.Len(t, tx.Redact, 1)
	assert.True(t, tx.Redact[0].Applied)
	assert.Equal(t, "redacted", tx.Redact[0].Reason)

	// Verify actual mutated log attributes in output.
	outAttrs := outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(1).Attributes()
	v, ok := outAttrs.Get("new_key")
	assert.True(t, ok)
	assert.Equal(t, "val", v.Str())
	v, ok = outAttrs.Get("env")
	assert.True(t, ok)
	assert.Equal(t, "staging", v.Str())
	v, ok = outAttrs.Get("region")
	assert.True(t, ok)
	assert.Equal(t, "us-central1", v.Str())
	v, ok = outAttrs.Get("secret")
	assert.True(t, ok)
	assert.Equal(t, "[REDACTED]", v.Str())
}

func TestPreviewLogs_JSONRoundTrip(t *testing.T) {
	tc := buildTestTelemetryCollector(t)
	tcJSON, err := protojson.Marshal(tc)
	require.NoError(t, err)

	ld := buildTestLogs()
	logsJSON, err := (&plog.JSONMarshaler{}).MarshalLogs(ld)
	require.NoError(t, err)

	outBytes, audit, err := PreviewLogs(logsJSON, tcJSON, FormatAuto)
	require.NoError(t, err)

	outLogs, err := (&plog.JSONUnmarshaler{}).UnmarshalLogs(outBytes)
	require.NoError(t, err)
	assertPreviewResults(t, outLogs, audit)
}

func TestPreviewLogs_ProtobufRoundTrip(t *testing.T) {
	tc := buildTestTelemetryCollector(t)
	tcProto, err := proto.Marshal(tc)
	require.NoError(t, err)

	ld := buildTestLogs()
	logsProto, err := (&plog.ProtoMarshaler{}).MarshalLogs(ld)
	require.NoError(t, err)

	outBytes, audit, err := PreviewLogs(logsProto, tcProto, FormatAuto)
	require.NoError(t, err)

	outLogs, err := (&plog.ProtoUnmarshaler{}).UnmarshalLogs(outBytes)
	require.NoError(t, err)
	assertPreviewResults(t, outLogs, audit)
}

func TestPreviewLogs_FilterPass2Drop(t *testing.T) {
	dropError := &policyv1.LogFilterPolicy{
		Id:     "drop-error",
		Action: policyv1.Action_ACTION_DROP.Enum(),
		Matchers: []*policyv1.LogMatcher{
			{
				Target: &policyv1.LogFieldSelector{
					Target: &policyv1.LogFieldSelector_RecordField{
						RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_SEVERITY_TEXT,
					},
				},
				Predicate: &policyv1.Predicate{
					Kind: &policyv1.Predicate_Glob{Glob: "ERROR"},
				},
			},
		},
	}

	escalateToError := &policyv1.LogTransformPolicy{
		Id: "escalate",
		Additions: []*policyv1.LogAddition{
			{
				Target: &policyv1.LogTargetSelector{
					Target: &policyv1.LogTargetSelector_RecordField{
						RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_SEVERITY_TEXT,
					},
				},
				Source: &policyv1.LogAddition_Value{
					Value: &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: "ERROR"}},
				},
				UpsertEnabled: proto.Bool(true),
			},
		},
	}

	tc := &xdsv1.TelemetryCollector{
		Policies: []*anypb.Any{mustAny(t, dropError), mustAny(t, escalateToError)},
	}
	tcJSON, err := protojson.Marshal(tc)
	require.NoError(t, err)

	ld := plog.NewLogs()
	lr := ld.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	lr.SetSeverityText("INFO")

	logsJSON, err := (&plog.JSONMarshaler{}).MarshalLogs(ld)
	require.NoError(t, err)

	outBytes, audit, err := PreviewLogs(logsJSON, tcJSON, FormatJSON)
	require.NoError(t, err)

	outLogs, err := (&plog.JSONUnmarshaler{}).UnmarshalLogs(outBytes)
	require.NoError(t, err)
	assert.Equal(t, 0, outLogs.ResourceLogs().Len())

	require.Len(t, audit.Resources, 1)
	assert.True(t, audit.Resources[0].Pruned)
	require.Len(t, audit.Resources[0].Scopes, 1)
	assert.True(t, audit.Resources[0].Scopes[0].Pruned)
	require.Len(t, audit.Resources[0].Scopes[0].Logs, 1)

	lp := audit.Resources[0].Scopes[0].Logs[0]
	assert.Equal(t, "dropped", lp.Outcome)
	assert.Nil(t, lp.OutputLocation)
	require.NotNil(t, lp.FilterPass1)
	assert.Equal(t, "pass_through", lp.FilterPass1.Decision)
	require.Len(t, lp.Transforms, 1)
	require.Len(t, lp.Transforms[0].Add, 1)
	assert.True(t, lp.Transforms[0].Add[0].Applied)
	assert.Equal(t, "overwritten", lp.Transforms[0].Add[0].Reason)
	require.NotNil(t, lp.FilterPass2)
	assert.Equal(t, "drop", lp.FilterPass2.Decision)
	assert.Len(t, lp.FilterPass2.MatchedPolicies, 1)
	assert.Equal(t, "drop-error", lp.FilterPass2.MatchedPolicies[0].PolicyID)
}

func TestPreviewLogs_MultiPolicyTieBreaking(t *testing.T) {
	first := &policyv1.LogTransformPolicy{
		Id: "a-first",
		Additions: []*policyv1.LogAddition{
			{
				Target: &policyv1.LogTargetSelector{
					Target: &policyv1.LogTargetSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"shared"}},
					},
				},
				Source: &policyv1.LogAddition_Value{
					Value: &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: "from-a"}},
				},
			},
		},
	}
	second := &policyv1.LogTransformPolicy{
		Id: "b-second",
		Additions: []*policyv1.LogAddition{
			{
				Target: &policyv1.LogTargetSelector{
					Target: &policyv1.LogTargetSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"shared"}},
					},
				},
				Source: &policyv1.LogAddition_Value{
					Value: &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: "from-b"}},
				},
			},
		},
	}

	// Intentionally pass b-second before a-first; engine must run a-first then b-second.
	tc := &xdsv1.TelemetryCollector{
		Policies: []*anypb.Any{mustAny(t, second), mustAny(t, first)},
	}
	tcProto, err := proto.Marshal(tc)
	require.NoError(t, err)

	ld := plog.NewLogs()
	ld.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	logsProto, err := (&plog.ProtoMarshaler{}).MarshalLogs(ld)
	require.NoError(t, err)

	outBytes, audit, err := PreviewLogs(logsProto, tcProto, FormatProtobuf)
	require.NoError(t, err)

	outLogs, err := (&plog.ProtoUnmarshaler{}).UnmarshalLogs(outBytes)
	require.NoError(t, err)
	v, ok := outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes().Get("shared")
	require.True(t, ok)
	assert.Equal(t, "from-a", v.Str())

	lp := audit.Resources[0].Scopes[0].Logs[0]
	require.Len(t, lp.Transforms, 2)
	assert.Equal(t, "a-first", lp.Transforms[0].PolicyID)
	assert.True(t, lp.Transforms[0].Add[0].Applied)
	assert.Equal(t, "added", lp.Transforms[0].Add[0].Reason)

	assert.Equal(t, "b-second", lp.Transforms[1].PolicyID)
	assert.False(t, lp.Transforms[1].Add[0].Applied)
	assert.Equal(t, "target_exists_no_upsert", lp.Transforms[1].Add[0].Reason)
}

func TestPreviewLogs_RedactReasonsAndRenameConflict(t *testing.T) {
	tx := &policyv1.LogTransformPolicy{
		Id: "tx-reasons",
		Renamings: []*policyv1.LogRenaming{
			{
				Source: &policyv1.LogAttributeSelector{
					Target: &policyv1.LogAttributeSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"src1"}},
					},
				},
				Target: &policyv1.LogAttributeSelector{
					Target: &policyv1.LogAttributeSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"dst_conflict"}},
					},
				},
			},
			{
				Source: &policyv1.LogAttributeSelector{
					Target: &policyv1.LogAttributeSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"src2"}},
					},
				},
				Target: &policyv1.LogAttributeSelector{
					Target: &policyv1.LogAttributeSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"dst_overwrite"}},
					},
				},
				UpsertEnabled: proto.Bool(true),
			},
		},
		Redactions: []*policyv1.LogRedaction{
			{
				Target: &policyv1.LogTargetSelector{
					Target: &policyv1.LogTargetSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"num_attr"}},
					},
				},
				Pattern: &policyv1.LogRedaction_Regex{Regex: `\d+`},
			},
			{
				Target: &policyv1.LogTargetSelector{
					Target: &policyv1.LogTargetSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"str_attr"}},
					},
				},
				Pattern: &policyv1.LogRedaction_Regex{Regex: `secret-\d+`},
			},
		},
	}

	tc := &xdsv1.TelemetryCollector{Policies: []*anypb.Any{mustAny(t, tx)}}
	tcJSON, err := protojson.Marshal(tc)
	require.NoError(t, err)

	ld := plog.NewLogs()
	attrs := ld.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty().Attributes()
	attrs.PutStr("src1", "v1")
	attrs.PutStr("dst_conflict", "keep")
	attrs.PutStr("src2", "v2")
	attrs.PutStr("dst_overwrite", "old")
	attrs.PutInt("num_attr", 42)
	attrs.PutStr("str_attr", "plain-text")

	logsJSON, err := (&plog.JSONMarshaler{}).MarshalLogs(ld)
	require.NoError(t, err)

	_, audit, err := PreviewLogs(logsJSON, tcJSON, FormatAuto)
	require.NoError(t, err)

	tp := audit.Resources[0].Scopes[0].Logs[0].Transforms[0]
	require.Len(t, tp.Rename, 2)
	assert.False(t, tp.Rename[0].Applied)
	assert.Equal(t, "destination_exists_no_upsert", tp.Rename[0].Reason)
	assert.True(t, tp.Rename[1].Applied)
	assert.Equal(t, "overwritten", tp.Rename[1].Reason)

	require.Len(t, tp.Redact, 2)
	assert.False(t, tp.Redact[0].Applied)
	assert.Equal(t, "not_a_string", tp.Redact[0].Reason)
	assert.False(t, tp.Redact[1].Applied)
	assert.Equal(t, "regex_no_match", tp.Redact[1].Reason)
}

func TestPreviewLogs_FailOpenPolicyErrors(t *testing.T) {
	dupA := &policyv1.LogTransformPolicy{
		Id: "dup-id",
		Additions: []*policyv1.LogAddition{
			{
				Target: &policyv1.LogTargetSelector{
					Target: &policyv1.LogTargetSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"k"}},
					},
				},
				Source: &policyv1.LogAddition_Value{
					Value: &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: "a"}},
				},
			},
		},
	}
	dupB := &policyv1.LogTransformPolicy{
		Id: "dup-id",
		Additions: []*policyv1.LogAddition{
			{
				Target: &policyv1.LogTargetSelector{
					Target: &policyv1.LogTargetSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"k"}},
					},
				},
				Source: &policyv1.LogAddition_Value{
					Value: &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: "b"}},
				},
			},
		},
	}
	valid := &policyv1.LogTransformPolicy{
		Id: "valid-add",
		Additions: []*policyv1.LogAddition{
			{
				Target: &policyv1.LogTargetSelector{
					Target: &policyv1.LogTargetSelector_LogAttributePath{
						LogAttributePath: &policyv1.AttributePath{Segments: []string{"ok"}},
					},
				},
				Source: &policyv1.LogAddition_Value{
					Value: &policyv1.Value{Kind: &policyv1.Value_StringValue{StringValue: "yes"}},
				},
			},
		},
	}

	tc := &xdsv1.TelemetryCollector{
		Policies: []*anypb.Any{mustAny(t, dupA), mustAny(t, dupB), mustAny(t, valid)},
	}
	tcJSON, err := protojson.Marshal(tc)
	require.NoError(t, err)

	ld := plog.NewLogs()
	ld.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	logsJSON, err := (&plog.JSONMarshaler{}).MarshalLogs(ld)
	require.NoError(t, err)

	outBytes, audit, err := PreviewLogs(logsJSON, tcJSON, FormatAuto)
	require.NoError(t, err)

	require.NotEmpty(t, audit.PolicyErrors)
	assert.Equal(t, "dup-id", audit.PolicyErrors[0].PolicyID)

	outLogs, err := (&plog.JSONUnmarshaler{}).UnmarshalLogs(outBytes)
	require.NoError(t, err)
	attrs := outLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes()
	_, hasDup := attrs.Get("k")
	assert.False(t, hasDup)
	v, hasValid := attrs.Get("ok")
	assert.True(t, hasValid)
	assert.Equal(t, "yes", v.Str())
}

func TestPreviewLogsData_DoesNotMutateInput(t *testing.T) {
	tc := buildTestTelemetryCollector(t)
	tcProto, err := proto.Marshal(tc)
	require.NoError(t, err)
	ps, err := unmarshalPolicySet(tcProto, FormatProtobuf)
	require.NoError(t, err)

	ld := buildTestLogs()
	outLogs, _, err := PreviewLogsData(ld, ps)
	require.NoError(t, err)

	// Input ld still has both resources and original attributes intact.
	assert.Equal(t, 2, ld.ResourceLogs().Len())
	assert.Equal(t, 1, outLogs.ResourceLogs().Len())

	inAttrs := ld.ResourceLogs().At(1).ScopeLogs().At(0).LogRecords().At(1).Attributes()
	_, hasOld := inAttrs.Get("old_key")
	_, hasNew := inAttrs.Get("new_key")
	assert.True(t, hasOld)
	assert.False(t, hasNew)
}
