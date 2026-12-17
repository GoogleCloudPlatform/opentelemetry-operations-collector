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

package policy_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/journaldsource"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/entry"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator/helper"
	_ "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator/parser/severity"
	_ "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator/transformer/filter"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/journaldreceiver"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

type stanzaSinkOperator struct {
	helper.BasicOperator
	entries []*entry.Entry
}

func (*stanzaSinkOperator) CanProcess() bool { return true }
func (s *stanzaSinkOperator) Process(_ context.Context, e *entry.Entry) error {
	s.entries = append(s.entries, e)
	return nil
}
func (s *stanzaSinkOperator) ProcessBatch(_ context.Context, es []*entry.Entry) error {
	s.entries = append(s.entries, es...)
	return nil
}
func (*stanzaSinkOperator) CanOutput() bool                     { return false }
func (*stanzaSinkOperator) Outputs() []operator.Operator        { return nil }
func (*stanzaSinkOperator) GetOutputIDs() []string              { return nil }
func (*stanzaSinkOperator) SetOutputs([]operator.Operator) error { return nil }
func (*stanzaSinkOperator) SetOutputIDs([]string)               {}

func ensureJournalctlInPath(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("journalctl"); err == nil {
		return
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "journalctl"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("failed to write stub journalctl: %v", err)
	}
	if existing := os.Getenv("PATH"); existing != "" {
		t.Setenv("PATH", dir+string(os.PathListSeparator)+existing)
	} else {
		t.Setenv("PATH", dir)
	}
}

func TestJournaldSourcePolicy_ReceiverConfigAndOperators(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("journald receiver config is only emitted on Linux")
	}
	ensureJournalctlInPath(t)

	ctx := context.Background()
	pol, err := journaldsource.NewPolicyFromProto(&policyv1.JournaldSourcePolicy{
		Id: "journald-contract-test",
	})
	if err != nil {
		t.Fatalf("NewPolicyFromProto failed: %v", err)
	}

	conf, err := pol.Evaluate(ctx)
	if err != nil {
		t.Fatalf("Evaluate failed: %v", err)
	}

	sub, err := conf.Sub("receivers::journald/googlecontrolplane")
	if err != nil {
		t.Fatalf("Sub(receivers::journald/googlecontrolplane) failed: %v", err)
	}

	rawCfg := journaldreceiver.NewFactory().CreateDefaultConfig()
	if err := sub.Unmarshal(rawCfg); err != nil {
		t.Fatalf("journaldreceiver config unmarshal failed: %v", err)
	}
	jcfg := rawCfg.(*journaldreceiver.JournaldConfig)

	if jcfg.InputConfig.ConvertMessageBytes {
		t.Fatalf("expected convert_message_bytes=false, got true")
	}
	if jcfg.InputConfig.ConvertToSemanticConventions {
		t.Fatalf("expected convert_to_semantic_conventions=false, got true")
	}
	if jcfg.InputConfig.Priority != "debug" {
		t.Fatalf("expected priority=%q, got %q", "debug", jcfg.InputConfig.Priority)
	}
	if jcfg.BaseConfig.StorageID == nil || jcfg.BaseConfig.StorageID.String() != googlepolicy.StorageExtensionID.String() {
		t.Fatalf("expected storage=%q, got %v", googlepolicy.StorageExtensionID.String(), jcfg.BaseConfig.StorageID)
	}
	if len(jcfg.BaseConfig.Operators) != 3 {
		t.Fatalf("expected 3 operators, got %d", len(jcfg.BaseConfig.Operators))
	}

	observedCore, observedLogs := observer.New(zapcore.WarnLevel)
	set := componenttest.NewNopTelemetrySettings()
	set.Logger = zap.New(observedCore)

	filterOp, err := jcfg.BaseConfig.Operators[0].Build(set)
	if err != nil {
		t.Fatalf("build exclude_collector_logs failed: %v", err)
	}
	decodeOp, err := jcfg.BaseConfig.Operators[1].Build(set)
	if err != nil {
		t.Fatalf("build decode_journald_bytes failed: %v", err)
	}
	sevOp, err := jcfg.BaseConfig.Operators[2].Build(set)
	if err != nil {
		t.Fatalf("build parse_journald_priority failed: %v", err)
	}

	sinkBasic, err := helper.NewBasicConfig("test_sink", "test_sink").Build(set)
	if err != nil {
		t.Fatalf("build test_sink failed: %v", err)
	}
	sink := &stanzaSinkOperator{BasicOperator: sinkBasic}

	filterOp.SetOutputIDs([]string{decodeOp.ID()})
	decodeOp.SetOutputIDs([]string{sevOp.ID()})
	sevOp.SetOutputIDs([]string{sink.ID()})
	if err := filterOp.SetOutputs([]operator.Operator{decodeOp}); err != nil {
		t.Fatalf("filterOp.SetOutputs failed: %v", err)
	}
	if err := decodeOp.SetOutputs([]operator.Operator{sevOp}); err != nil {
		t.Fatalf("decodeOp.SetOutputs failed: %v", err)
	}
	if err := sevOp.SetOutputs([]operator.Operator{sink}); err != nil {
		t.Fatalf("sevOp.SetOutputs failed: %v", err)
	}

	tests := []struct {
		name        string
		body        map[string]any
		wantDropped bool
		wantSev     entry.Severity
		wantSevText string
	}{
		{name: "priority_0_emerg", body: map[string]any{"PRIORITY": "0", "MESSAGE": "emerg"}, wantSev: entry.Fatal, wantSevText: "FATAL"},
		{name: "priority_1_alert", body: map[string]any{"PRIORITY": "1", "MESSAGE": "alert"}, wantSev: entry.Error3, wantSevText: "ERROR3"},
		{name: "priority_2_crit", body: map[string]any{"PRIORITY": "2", "MESSAGE": "crit"}, wantSev: entry.Error2, wantSevText: "ERROR2"},
		{name: "priority_3_err", body: map[string]any{"PRIORITY": "3", "MESSAGE": "err"}, wantSev: entry.Error, wantSevText: "ERROR"},
		{name: "priority_4_warn", body: map[string]any{"PRIORITY": "4", "MESSAGE": "warn"}, wantSev: entry.Warn, wantSevText: "WARN"},
		{name: "priority_5_notice", body: map[string]any{"PRIORITY": "5", "MESSAGE": "notice"}, wantSev: entry.Info2, wantSevText: "INFO2"},
		{name: "priority_6_info", body: map[string]any{"PRIORITY": "6", "MESSAGE": "info"}, wantSev: entry.Info, wantSevText: "INFO"},
		{name: "priority_7_debug", body: map[string]any{"PRIORITY": "7", "MESSAGE": "debug"}, wantSev: entry.Debug, wantSevText: "DEBUG"},
		{name: "priority_repeated_array", body: map[string]any{"PRIORITY": []any{"6", "3"}, "MESSAGE": "dup"}, wantSev: entry.Default, wantSevText: ""},
		{name: "priority_missing", body: map[string]any{"MESSAGE": "no priority"}, wantSev: entry.Default, wantSevText: ""},
		{name: "priority_nil", body: map[string]any{"PRIORITY": nil, "MESSAGE": "nil priority"}, wantSev: entry.Default, wantSevText: ""},
		{name: "priority_out_of_range_8", body: map[string]any{"PRIORITY": "8", "MESSAGE": "8"}, wantSev: entry.Default, wantSevText: ""},
		{name: "priority_stanza_alias_24", body: map[string]any{"PRIORITY": "24", "MESSAGE": "24"}, wantSev: entry.Default, wantSevText: ""},
		{name: "priority_word_info", body: map[string]any{"PRIORITY": "info", "MESSAGE": "word"}, wantSev: entry.Default, wantSevText: ""},
		{name: "priority_leading_zero_06", body: map[string]any{"PRIORITY": "06", "MESSAGE": "06"}, wantSev: entry.Default, wantSevText: ""},
		{name: "priority_int_6", body: map[string]any{"PRIORITY": 6, "MESSAGE": "int"}, wantSev: entry.Default, wantSevText: ""},
		{name: "non_collector_service", body: map[string]any{"_COMM": "sshd", "_SYSTEMD_UNIT": "ssh.service", "PRIORITY": "6"}, wantSev: entry.Info, wantSevText: "INFO"},
		{name: "self_log_comm", body: map[string]any{"_COMM": "otelcol-google", "PRIORITY": "6"}, wantDropped: true},
		{name: "self_log_systemd_unit", body: map[string]any{"_SYSTEMD_UNIT": "otelcol-google.service", "PRIORITY": "6"}, wantDropped: true},
		{name: "self_log_syslog_identifier", body: map[string]any{"SYSLOG_IDENTIFIER": "otelcol-google", "PRIORITY": "6"}, wantDropped: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sink.entries = nil
			e := entry.New()
			e.Body = tc.body

			if err := filterOp.Process(ctx, e); err != nil {
				t.Fatalf("Process returned unexpected error: %v", err)
			}
			if tc.wantDropped {
				if len(sink.entries) != 0 {
					t.Fatalf("expected entry to be dropped, got %d entries", len(sink.entries))
				}
				return
			}
			if len(sink.entries) != 1 {
				t.Fatalf("expected 1 entry, got %d", len(sink.entries))
			}
			got := sink.entries[0]
			if got.Severity != tc.wantSev || got.SeverityText != tc.wantSevText {
				t.Errorf("severity mismatch: got (%v, %q), want (%v, %q)", got.Severity, got.SeverityText, tc.wantSev, tc.wantSevText)
			}
		})
	}

	if logs := observedLogs.All(); len(logs) > 0 {
		t.Errorf("expected no warn/error operator logs, got %d: %+v", len(logs), logs)
	}
}
