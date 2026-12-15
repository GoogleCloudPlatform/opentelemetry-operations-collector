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

//go:build linux

package policy_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/go-cmp/cmp"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
)

func byteSliceJSON(s string) []int {
	out := make([]int, len(s))
	for i := 0; i < len(s); i++ {
		out[i] = int(s[i])
	}
	return out
}

func TestPolicy_JournaldDecodeByteArrays(t *testing.T) {
	ensureJournalctlInPath(t)
	otelcolBin := resolveOtelcolBinary(t)
	tempDir := t.TempDir()
	policiesDir := filepath.Join(tempDir, "policies")
	if err := os.MkdirAll(policiesDir, 0755); err != nil {
		t.Fatalf("mkdir policies: %v", err)
	}

	policies := map[string]string{
		"01-journald.json": `{
  "type": "journald_source",
  "id": "journald-src"
}`,
		"02-drop.json": `{
  "type": "log_filter",
  "id": "drop-token",
  "action": "ACTION_DROP",
  "matchers": [
    {
      "target": { "body_field_path": { "segments": ["MESSAGE"] } },
      "predicate": { "containment": { "string_value": "DROP_TOKEN" } }
    }
  ]
}`,
		"03-redact.json": `{
  "type": "log_transform",
  "id": "redact-secret",
  "redactions": [
    {
      "target": { "body_field_path": { "segments": ["MESSAGE"] } },
      "regex": "SECRET_TOKEN_[0-9]+"
    },
    {
      "target": { "body_field_path": { "segments": ["CUSTOM_FIELD"] } },
      "regex": "SECRET_TOKEN_[0-9]+"
    }
  ]
}`,
	}
	for name, body := range policies {
		if err := os.WriteFile(filepath.Join(policiesDir, name), []byte(body), 0644); err != nil {
			t.Fatalf("write policy %s: %v", name, err)
		}
	}

	rawEntries := []map[string]any{
		{"CASE": "utf8_keep", "PRIORITY": "6", "MESSAGE": "KEEP_UTF8 SECRET_TOKEN_11111"},
		{"CASE": "utf8_drop", "PRIORITY": "6", "MESSAGE": "DROP_TOKEN plain"},
		{"CASE": "tab_drop", "PRIORITY": "6", "MESSAGE": "DROP_TOKEN\twith tab"},
		{"CASE": "ff_keep", "PRIORITY": "6", "MESSAGE": byteSliceJSON("KEEP_FF \xff SECRET_TOKEN_22222")},
		{"CASE": "ff_drop", "PRIORITY": "6", "MESSAGE": byteSliceJSON("DROP_TOKEN \xff SECRET_TOKEN_22222")},
		{"CASE": "nul_drop", "PRIORITY": "6", "MESSAGE": byteSliceJSON("DROP_TOKEN \x00 SECRET_TOKEN_33333")},
		{"CASE": "ansi_drop", "PRIORITY": "6", "MESSAGE": byteSliceJSON("DROP_TOKEN \x1b[31mred\x1b[0m SECRET_TOKEN_44444")},
		{"CASE": "cr_drop", "PRIORITY": "6", "MESSAGE": byteSliceJSON("DROP_TOKEN line1\rline2 SECRET_TOKEN_55555")},
		{"CASE": "bel_drop", "PRIORITY": "6", "MESSAGE": byteSliceJSON("DROP_TOKEN \x07 SECRET_TOKEN_66666")},
		{"CASE": "ctrl_keep", "PRIORITY": "6", "MESSAGE": byteSliceJSON("KEEP_CTRL \x00 \x1b[31m \r \x07 SECRET_TOKEN_88888")},
		{"CASE": "dup_msg", "PRIORITY": "6", "MESSAGE": []any{"DUP_FIRST", "DUP_SECOND"}},
		{"CASE": "dup_mixed", "PRIORITY": "6", "MESSAGE": []any{"plain", byteSliceJSON("MIXED \xff tail")}},
		{"CASE": "custom_ff", "PRIORITY": "6", "_COMM": byteSliceJSON("app\xff"), "MESSAGE": "CUSTOM_FF_MSG", "CUSTOM_FIELD": byteSliceJSON("VAL \xff SECRET_TOKEN_99999")},
		{"CASE": "self_log", "PRIORITY": "6", "_COMM": "otelcol-google", "MESSAGE": byteSliceJSON("SELF \xff")},
		{"CASE": "sentinel", "PRIORITY": "6", "MESSAGE": "DONE"},
	}

	var lines bytes.Buffer
	baseUS := int64(1700000000000000)
	for i, rec := range rawEntries {
		rec["__REALTIME_TIMESTAMP"] = fmt.Sprintf("%d", baseUS+int64(i))
		rec["__CURSOR"] = fmt.Sprintf("cursor-%d", i)
		encoded, err := json.Marshal(rec)
		if err != nil {
			t.Fatalf("marshal entry %d: %v", i, err)
		}
		lines.Write(encoded)
		lines.WriteByte('\n')
	}

	dataPath := filepath.Join(tempDir, "journal.jsonl")
	if err := os.WriteFile(dataPath, lines.Bytes(), 0644); err != nil {
		t.Fatalf("write journal.jsonl: %v", err)
	}
	fakeJournalctl := filepath.Join(tempDir, "journalctl")
	script := fmt.Sprintf("#!/bin/sh\ncat %q\nexec sleep 60\n", dataPath)
	if err := os.WriteFile(fakeJournalctl, []byte(script), 0755); err != nil {
		t.Fatalf("write fake journalctl: %v", err)
	}

	overridePath := filepath.Join(tempDir, "journalctl_override.yaml")
	storageDir := filepath.Join(tempDir, "storage")
	overrideCfg := fmt.Sprintf("extensions:\n  file_storage/googlecontrolplane:\n    directory: %q\nreceivers:\n  journald/googlecontrolplane:\n    journalctl_path: %q\n", storageDir, fakeJournalctl)
	if err := os.WriteFile(overridePath, []byte(overrideCfg), 0644); err != nil {
		t.Fatalf("write override yaml: %v", err)
	}

	h := startTestHarness(t, otelcolBin, tempDir, policiesDir, overridePath)

	var gotByCase map[string]map[string]any
	var collectedBatches []plog.Logs
	collect := func() {
		collectedBatches = h.selfMockSrv.CollectedLogs()
		gotByCase = make(map[string]map[string]any, len(rawEntries))
		for _, ld := range collectedBatches {
			for i := 0; i < ld.ResourceLogs().Len(); i++ {
				rl := ld.ResourceLogs().At(i)
				for j := 0; j < rl.ScopeLogs().Len(); j++ {
					sl := rl.ScopeLogs().At(j)
					for k := 0; k < sl.LogRecords().Len(); k++ {
						lr := sl.LogRecords().At(k)
						if lr.Body().Type() != pcommon.ValueTypeMap {
							continue
						}
						caseVal, ok := lr.Body().Map().Get("CASE")
						if !ok {
							continue
						}
						gotByCase[caseVal.Str()] = lr.Body().Map().AsRaw()
					}
				}
			}
		}
	}

	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		collect()
		if _, done := gotByCase["sentinel"]; done {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	h.col.shutdown(t)
	collect()

	if _, done := gotByCase["sentinel"]; !done {
		t.Fatalf("timed out waiting for sentinel journald record; got cases=%v\nlogs:\n%s", gotByCase, h.col.logs())
	}

	for _, dropped := range []string{"utf8_drop", "tab_drop", "ff_drop", "nul_drop", "ansi_drop", "cr_drop", "bel_drop", "self_log"} {
		if got, exists := gotByCase[dropped]; exists {
			t.Errorf("expected case %q to be dropped, got %#v", dropped, got)
		}
	}

	wantMessages := map[string]any{
		"utf8_keep": "KEEP_UTF8 [REDACTED]",
		"ff_keep":   "KEEP_FF \ufffd [REDACTED]",
		"ctrl_keep": "KEEP_CTRL \x00 \x1b[31m \r \x07 [REDACTED]",
		"dup_msg":   []any{"DUP_FIRST", "DUP_SECOND"},
		"dup_mixed": []any{"plain", "MIXED \ufffd tail"},
		"custom_ff": "CUSTOM_FF_MSG",
	}
	for name, wantMsg := range wantMessages {
		rec, exists := gotByCase[name]
		if !exists {
			t.Errorf("expected case %q to be emitted", name)
			continue
		}
		if diff := cmp.Diff(wantMsg, rec["MESSAGE"]); diff != "" {
			t.Errorf("case %q MESSAGE mismatch (-want +got):\n%s", name, diff)
		}
	}
	if customRec, exists := gotByCase["custom_ff"]; exists {
		if got := customRec["CUSTOM_FIELD"]; got != "VAL \ufffd [REDACTED]" {
			t.Errorf("case custom_ff CUSTOM_FIELD = %#v, want %q", got, "VAL \ufffd [REDACTED]")
		}
		if got := customRec["_COMM"]; got != "app\ufffd" {
			t.Errorf("case custom_ff _COMM = %#v, want %q", got, "app\ufffd")
		}
	}

	// Verify OTLP JSON and protobuf encodings remain valid UTF-8 with no raw 0xff payload bytes.
	var jsonMarshaler plog.JSONMarshaler
	var protoMarshaler plog.ProtoMarshaler
	var protoUnmarshaler plog.ProtoUnmarshaler
	for i, ld := range collectedBatches {
		jb, err := jsonMarshaler.MarshalLogs(ld)
		if err != nil {
			t.Fatalf("MarshalLogs(json) batch %d: %v", i, err)
		}
		if !utf8.Valid(jb) {
			t.Errorf("OTLP JSON batch %d is not valid UTF-8", i)
		}
		if !json.Valid(jb) {
			t.Errorf("OTLP JSON batch %d is not valid JSON", i)
		}
		pb, err := protoMarshaler.MarshalLogs(ld)
		if err != nil {
			t.Fatalf("MarshalLogs(proto) batch %d: %v", i, err)
		}
		if bytes.Contains(pb, []byte("KEEP_FF \xff")) || bytes.Contains(pb, []byte("VAL \xff")) {
			t.Errorf("OTLP protobuf batch %d contains raw 0xff payload bytes", i)
		}
		if _, err := protoUnmarshaler.UnmarshalLogs(pb); err != nil {
			t.Fatalf("UnmarshalLogs(proto) batch %d: %v", i, err)
		}
	}

	if logs := h.col.logs(); strings.Contains(logs, "Failed to process entry") {
		t.Errorf("unexpected operator processing error in collector logs:\n%s", logs)
	}
}
