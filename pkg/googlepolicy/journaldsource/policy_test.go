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

package journaldsource

import (
	"context"
	"errors"
	"testing"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"google.golang.org/protobuf/proto"
)

func TestPolicy_Validation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		proto   *policyv1.JournaldSourcePolicy
		wantErr error
	}{
		{
			name:    "nil proto",
			proto:   nil,
			wantErr: ErrNilProto,
		},
		{
			name: "empty id",
			proto: &policyv1.JournaldSourcePolicy{
				Id: "",
			},
			wantErr: ErrMissingID,
		},
		{
			name: "valid policy",
			proto: &policyv1.JournaldSourcePolicy{
				Id: "system-journal",
			},
			wantErr: nil,
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pol, err := NewPolicyFromProto(tc.proto)
			if tc.wantErr != nil {
				require.Error(t, err)
				assert.True(t, errors.Is(err, tc.wantErr), "expected error %v, got %v", tc.wantErr, err)
				assert.Nil(t, pol)
			} else {
				require.NoError(t, err)
				require.NotNil(t, pol)
				assert.Equal(t, tc.proto.GetId(), pol.PolicyName())
				assert.Equal(t, PolicyType, pol.PolicyType())
				assert.Equal(t, googlepolicy.PolicyClassSource, pol.PolicyClass())
			}
		})
	}
}

func TestPolicy_ReceiverIDs(t *testing.T) {
	t.Parallel()

	pol, err := NewPolicyFromProto(&policyv1.JournaldSourcePolicy{
		Id: "journald-test",
	})
	require.NoError(t, err)

	if isSupported() {
		assert.Equal(t, []component.ID{receiverID}, pol.LogReceiverIDs())
	} else {
		assert.Nil(t, pol.LogReceiverIDs())
	}
	assert.Nil(t, (*Policy)(nil).LogReceiverIDs())
	assert.Nil(t, pol.MetricReceiverIDs())
	assert.Nil(t, pol.TraceReceiverIDs())
}

func assertJournaldReceiverConfig(t *testing.T, raw map[string]any) {
	t.Helper()

	receivers, ok := raw["receivers"].(map[string]any)
	require.True(t, ok, "receivers key must be a map")

	journaldCfg, ok := receivers[receiverID.String()].(map[string]any)
	require.True(t, ok, "journald/googlecontrolplane receiver must be present")
	assert.Equal(t, false, journaldCfg["convert_message_bytes"])
	assert.Equal(t, false, journaldCfg["convert_to_semantic_conventions"])
	assert.Equal(t, "debug", journaldCfg["priority"])
	assert.Equal(t, googlepolicy.StorageExtensionID.String(), journaldCfg["storage"])

	operators, ok := journaldCfg["operators"].([]any)
	require.True(t, ok, "operators key must be a slice")
	require.Len(t, operators, 3)

	op0, ok := operators[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "filter", op0["type"])
	assert.Equal(t, "exclude_collector_logs", op0["id"])
	assert.Equal(t,
		`(body._COMM != nil && body._COMM == "otelcol-google") || `+
			`(body._SYSTEMD_UNIT != nil && body._SYSTEMD_UNIT == "otelcol-google.service") || `+
			`(body.SYSLOG_IDENTIFIER != nil && body.SYSLOG_IDENTIFIER == "otelcol-google")`,
		op0["expr"])

	op1, ok := operators[1].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, decodeBytesOperatorType, op1["type"])
	assert.Equal(t, decodeBytesOperatorID, op1["id"])

	op2, ok := operators[2].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "severity_parser", op2["type"])
	assert.Equal(t, "parse_journald_priority", op2["id"])
	assert.Equal(t, `type(body.PRIORITY) == "string" && body.PRIORITY in ["0", "1", "2", "3", "4", "5", "6", "7"]`, op2["if"])
	assert.Equal(t, "body.PRIORITY", op2["parse_from"])
	assert.Equal(t, "none", op2["preset"])
	assert.Equal(t, true, op2["overwrite_text"])
	mapping, ok := op2["mapping"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, map[string]any{
		"fatal":  "0",
		"error3": "1",
		"error2": "2",
		"error":  "3",
		"warn":   "4",
		"info2":  "5",
		"info":   "6",
		"debug":  "7",
	}, mapping)
}

func TestPolicy_ReceiverConfig(t *testing.T) {
	t.Parallel()
	assertJournaldReceiverConfig(t, receiverConfig())
}

func TestPolicy_Evaluate(t *testing.T) {
	t.Parallel()

	pol, err := NewPolicyFromProto(&policyv1.JournaldSourcePolicy{
		Id: "journald-sys",
	})
	require.NoError(t, err)

	conf, err := pol.Evaluate(context.Background())
	require.NoError(t, err)
	require.NotNil(t, conf)

	if isSupported() {
		assertJournaldReceiverConfig(t, conf.ToStringMap())
	} else {
		assert.Empty(t, conf.ToStringMap())
	}
}

func TestPolicy_Evaluate_InvalidPolicy(t *testing.T) {
	t.Parallel()

	pol := &Policy{
		proto: &policyv1.JournaldSourcePolicy{
			Id: "",
		},
	}
	conf, err := pol.Evaluate(context.Background())
	require.Error(t, err)
	assert.Nil(t, conf)
}

func TestDriver_LoadPolicy(t *testing.T) {
	t.Parallel()

	t.Run("load from valid map", func(t *testing.T) {
		t.Parallel()
		p, err := driver.LoadPolicy(map[string]any{
			"id": "my-journald",
		})
		require.NoError(t, err)
		require.NotNil(t, p)
		assert.Equal(t, "my-journald", p.PolicyName())
		assert.Equal(t, PolicyType, p.PolicyType())
		jp, ok := p.(*Policy)
		require.True(t, ok)
		assert.True(t, proto.Equal(&policyv1.JournaldSourcePolicy{Id: "my-journald"}, jp.Proto()))
		assert.Nil(t, (*Policy)(nil).Proto())
	})

	t.Run("duplicate policy IDs deduplicate when identical", func(t *testing.T) {
		t.Parallel()
		raw := map[string]any{"type": PolicyType, "id": "journald-dup"}
		psSame, err := googlepolicy.MakePolicySet("rev-same", []map[string]any{raw, raw})
		require.NoError(t, err)
		assert.Len(t, psSame.Policies, 1)
	})

	t.Run("load from missing id", func(t *testing.T) {
		t.Parallel()
		p, err := driver.LoadPolicy(map[string]any{})
		require.Error(t, err)
		assert.Nil(t, p)
	})

	t.Run("load from nil map", func(t *testing.T) {
		t.Parallel()
		p, err := driver.LoadPolicy(nil)
		require.Error(t, err)
		assert.Nil(t, p)
	})
}

func TestPolicy_Consolidate(t *testing.T) {
	t.Parallel()

	p1, err := NewPolicyFromProto(&policyv1.JournaldSourcePolicy{Id: "journald-1"})
	require.NoError(t, err)

	p2, err := NewPolicyFromProto(&policyv1.JournaldSourcePolicy{Id: "journald-2"})
	require.NoError(t, err)

	t.Run("empty slice returns receiver policy", func(t *testing.T) {
		t.Parallel()
		res, err := p1.Consolidate(nil)
		require.NoError(t, err)
		assert.Equal(t, p1, res)
	})

	t.Run("single policy returns receiver policy", func(t *testing.T) {
		t.Parallel()
		res, err := p1.Consolidate([]googlepolicy.SourcePolicy{p1})
		require.NoError(t, err)
		assert.Equal(t, p1, res)
	})

	t.Run("multiple valid policies consolidate into single policy", func(t *testing.T) {
		t.Parallel()
		res, err := p1.Consolidate([]googlepolicy.SourcePolicy{p1, p2})
		require.NoError(t, err)
		assert.Equal(t, p1, res)
		assert.Equal(t, "journald-1", res.PolicyName())
		jp, ok := res.(*Policy)
		require.True(t, ok)
		if isSupported() {
			assert.Equal(t, []component.ID{receiverID}, jp.LogReceiverIDs())
		} else {
			assert.Nil(t, jp.LogReceiverIDs())
		}
	})

	t.Run("invalid receiver returns error", func(t *testing.T) {
		t.Parallel()
		badReceiver := &Policy{proto: &policyv1.JournaldSourcePolicy{Id: ""}}
		res, err := badReceiver.Consolidate(nil)
		require.ErrorIs(t, err, ErrMissingID)
		assert.Nil(t, res)

		nilReceiver := &Policy{}
		res, err = nilReceiver.Consolidate([]googlepolicy.SourcePolicy{p1})
		require.ErrorIs(t, err, ErrNilProto)
		assert.Nil(t, res)
	})

	t.Run("invalid policy in slice returns error", func(t *testing.T) {
		t.Parallel()
		bad := &Policy{proto: &policyv1.JournaldSourcePolicy{Id: ""}}
		res, err := p1.Consolidate([]googlepolicy.SourcePolicy{p1, bad})
		require.ErrorIs(t, err, ErrMissingID)
		assert.Nil(t, res)
	})

	t.Run("wrong type returns error", func(t *testing.T) {
		t.Parallel()
		res, err := p1.Consolidate([]googlepolicy.SourcePolicy{p1, nil})
		require.Error(t, err)
		assert.Nil(t, res)
	})
}

func FuzzPolicy_LoadAndValidate(f *testing.F) {
	f.Add("journald-1")
	f.Add("")
	f.Add("special/id@chars!")

	f.Fuzz(func(t *testing.T, id string) {
		pb := &policyv1.JournaldSourcePolicy{Id: id}
		pol, err := NewPolicyFromProto(pb)
		if id == "" {
			require.ErrorIs(t, err, ErrMissingID)
			assert.Nil(t, pol)
		} else {
			require.NoError(t, err)
			require.NotNil(t, pol)
			assert.Equal(t, id, pol.PolicyName())

			conf, err := pol.Evaluate(context.Background())
			require.NoError(t, err)
			assert.NotNil(t, conf)
		}
	})
}
