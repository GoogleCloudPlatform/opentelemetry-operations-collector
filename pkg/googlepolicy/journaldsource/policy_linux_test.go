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

package journaldsource

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
)

func TestPolicy_LinuxJournalctlLookup(t *testing.T) {
	tests := []struct {
		name      string
		setupPath func(t *testing.T)
		wantEmit  bool
	}{
		{
			name: "executable journalctl in PATH",
			setupPath: func(t *testing.T) {
				dir := t.TempDir()
				require.NoError(t, os.WriteFile(filepath.Join(dir, journalctlBinary), []byte("#!/bin/sh\n"), 0o755))
				t.Setenv("PATH", dir)
			},
			wantEmit: true,
		},
		{
			name: "journalctl missing from PATH",
			setupPath: func(t *testing.T) {
				t.Setenv("PATH", t.TempDir())
			},
			wantEmit: false,
		},
		{
			name: "empty PATH",
			setupPath: func(t *testing.T) {
				t.Setenv("PATH", "")
			},
			wantEmit: false,
		},
		{
			name: "unset PATH",
			setupPath: func(t *testing.T) {
				t.Setenv("PATH", "")
				require.NoError(t, os.Unsetenv("PATH"))
			},
			wantEmit: false,
		},
		{
			name: "non-executable journalctl in PATH",
			setupPath: func(t *testing.T) {
				dir := t.TempDir()
				require.NoError(t, os.WriteFile(filepath.Join(dir, journalctlBinary), []byte("#!/bin/sh\n"), 0o644))
				t.Setenv("PATH", dir)
			},
			wantEmit: false,
		},
		{
			name: "directory named journalctl in PATH",
			setupPath: func(t *testing.T) {
				dir := t.TempDir()
				require.NoError(t, os.Mkdir(filepath.Join(dir, journalctlBinary), 0o755))
				t.Setenv("PATH", dir)
			},
			wantEmit: false,
		},
		{
			name: "broken symlink named journalctl in PATH",
			setupPath: func(t *testing.T) {
				dir := t.TempDir()
				require.NoError(t, os.Symlink(filepath.Join(dir, "missing-target"), filepath.Join(dir, journalctlBinary)))
				t.Setenv("PATH", dir)
			},
			wantEmit: false,
		},
		{
			name: "relative dot PATH rejected like exec.Command",
			setupPath: func(t *testing.T) {
				dir := t.TempDir()
				require.NoError(t, os.WriteFile(filepath.Join(dir, journalctlBinary), []byte("#!/bin/sh\n"), 0o755))
				t.Chdir(dir)
				t.Setenv("PATH", ".")
			},
			wantEmit: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.setupPath(t)

			p1, err := NewPolicyFromProto(&policyv1.JournaldSourcePolicy{Id: "journald-1"})
			require.NoError(t, err)
			require.NoError(t, p1.Validate())

			p2, err := NewPolicyFromProto(&policyv1.JournaldSourcePolicy{Id: "journald-2"})
			require.NoError(t, err)

			consolidated, err := p1.Consolidate([]googlepolicy.SourcePolicy{p1, p2})
			require.NoError(t, err)

			for _, pol := range []googlepolicy.SourcePolicy{p1, consolidated} {
				conf, evalErr := pol.Evaluate(context.Background())
				require.NoError(t, evalErr)
				require.NotNil(t, conf)
				if tc.wantEmit {
					assertJournaldReceiverConfig(t, conf.ToStringMap())
					assert.Equal(t, []component.ID{receiverID}, pol.LogReceiverIDs())
				} else {
					assert.Empty(t, conf.ToStringMap())
					assert.Nil(t, pol.LogReceiverIDs())
				}
			}
		})
	}
}

func TestPolicy_LinuxSupportSnapshotConsistentWithPATHChange(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)

	absent, err := NewPolicyFromProto(&policyv1.JournaldSourcePolicy{Id: "journald-absent"})
	require.NoError(t, err)

	// Adding journalctl after construction must not cause Evaluate and LogReceiverIDs to diverge.
	bin := filepath.Join(dir, journalctlBinary)
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755))

	conf, err := absent.Evaluate(context.Background())
	require.NoError(t, err)
	assert.Empty(t, conf.ToStringMap())
	assert.Nil(t, absent.LogReceiverIDs())

	// A freshly constructed policy picks up journalctl and stays consistent if it is later removed.
	present, err := NewPolicyFromProto(&policyv1.JournaldSourcePolicy{Id: "journald-present"})
	require.NoError(t, err)
	require.NoError(t, os.Remove(bin))

	conf, err = present.Evaluate(context.Background())
	require.NoError(t, err)
	assertJournaldReceiverConfig(t, conf.ToStringMap())
	assert.Equal(t, []component.ID{receiverID}, present.LogReceiverIDs())
}
