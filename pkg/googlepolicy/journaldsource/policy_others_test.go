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

//go:build !linux

package journaldsource

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPolicy_NonLinuxAlwaysNoOp(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "journalctl"), []byte(""), 0o755))
	t.Setenv("PATH", dir)

	assert.False(t, isSupported())

	pol, err := NewPolicyFromProto(&policyv1.JournaldSourcePolicy{Id: "journald-nonlinux"})
	require.NoError(t, err)
	require.NoError(t, pol.Validate())

	conf, err := pol.Evaluate(context.Background())
	require.NoError(t, err)
	assert.Empty(t, conf.ToStringMap())
	assert.Nil(t, pol.LogReceiverIDs())
}
