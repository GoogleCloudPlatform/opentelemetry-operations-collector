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

package udplogsource

import (
	"context"
	"errors"
	"testing"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/internal/netlogsource"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

func withAllowAllBindCheck(t *testing.T) {
	t.Helper()
	orig := netlogsource.CheckBindPermissionFunc
	netlogsource.CheckBindPermissionFunc = func(uint16) error { return nil }
	t.Cleanup(func() { netlogsource.CheckBindPermissionFunc = orig })
}

func TestNewPolicyFromProto_Validation(t *testing.T) {
	withAllowAllBindCheck(t)

	tests := []struct {
		name      string
		proto     *policyv1.UdpLogSourcePolicy
		wantErr   error
		wantAddrs []string
	}{
		{
			name:    "nil proto",
			proto:   nil,
			wantErr: ErrNilProto,
		},
		{
			name:    "empty id",
			proto:   &policyv1.UdpLogSourcePolicy{Id: "", ListenAddress: "127.0.0.1:1514"},
			wantErr: ErrMissingID,
		},
		{
			name:    "whitespace only id",
			proto:   &policyv1.UdpLogSourcePolicy{Id: "   \t\n ", ListenAddress: "127.0.0.1:1514"},
			wantErr: ErrMissingID,
		},
		{
			name:    "empty id and listen_address reports missing id",
			proto:   &policyv1.UdpLogSourcePolicy{},
			wantErr: ErrMissingID,
		},
		{
			name:    "empty listen_address",
			proto:   &policyv1.UdpLogSourcePolicy{Id: "udp-1", ListenAddress: ""},
			wantErr: ErrMissingListenAddress,
		},
		{
			name:    "bare port",
			proto:   &policyv1.UdpLogSourcePolicy{Id: "udp-1", ListenAddress: ":1514"},
			wantErr: ErrInvalidListenAddress,
		},
		{
			name:    "hostname",
			proto:   &policyv1.UdpLogSourcePolicy{Id: "udp-1", ListenAddress: "localhost:1514"},
			wantErr: ErrInvalidListenAddress,
		},
		{
			name:    "unbracketed ipv6",
			proto:   &policyv1.UdpLogSourcePolicy{Id: "udp-1", ListenAddress: "::1:1514"},
			wantErr: ErrInvalidListenAddress,
		},
		{
			name:    "ipv6 zone id",
			proto:   &policyv1.UdpLogSourcePolicy{Id: "udp-1", ListenAddress: "[fe80::1%eth0]:1514"},
			wantErr: ErrInvalidListenAddress,
		},
		{
			name:    "port zero",
			proto:   &policyv1.UdpLogSourcePolicy{Id: "udp-1", ListenAddress: "127.0.0.1:0"},
			wantErr: ErrInvalidListenAddress,
		},
		{
			name:    "port leading zero",
			proto:   &policyv1.UdpLogSourcePolicy{Id: "udp-1", ListenAddress: "127.0.0.1:0514"},
			wantErr: ErrInvalidListenAddress,
		},
		{
			name:    "ipv4 leading zero",
			proto:   &policyv1.UdpLogSourcePolicy{Id: "udp-1", ListenAddress: "010.0.0.1:1514"},
			wantErr: ErrInvalidListenAddress,
		},
		{
			name:    "dollar char",
			proto:   &policyv1.UdpLogSourcePolicy{Id: "udp-1", ListenAddress: "127.0.0.1:${PORT}"},
			wantErr: ErrInvalidListenAddress,
		},
		{
			name:      "valid ipv4 loopback",
			proto:     &policyv1.UdpLogSourcePolicy{Id: "udp-1", ListenAddress: "127.0.0.1:1514"},
			wantAddrs: []string{"127.0.0.1:1514"},
		},
		{
			name:      "valid ipv6 normalized",
			proto:     &policyv1.UdpLogSourcePolicy{Id: "udp-v6", ListenAddress: "[0:0::0001]:1514"},
			wantAddrs: []string{"[::1]:1514"},
		},
		{
			name:      "valid ipv4-mapped ipv6 unmapped",
			proto:     &policyv1.UdpLogSourcePolicy{Id: "udp-mapped", ListenAddress: "[::ffff:127.0.0.1]:1514"},
			wantAddrs: []string{"127.0.0.1:1514"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, err := NewPolicyFromProto(tc.proto)
			if tc.wantErr != nil {
				require.Error(t, err)
				assert.True(t, errors.Is(err, tc.wantErr), "expected error wrapping %v, got %v", tc.wantErr, err)
				assert.Nil(t, p)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, p)
			assert.Equal(t, tc.proto.GetId(), p.PolicyName())
			assert.Equal(t, PolicyType, p.PolicyType())
			assert.Equal(t, googlepolicy.PolicyClassSource, p.PolicyClass())
			assert.Equal(t, tc.wantAddrs, p.ListenAddresses())
			assert.Nil(t, p.MetricReceiverIDs())
			assert.Nil(t, p.TraceReceiverIDs())
			assert.True(t, proto.Equal(tc.proto, p.Proto()))
		})
	}
}

func TestPrivilegedPortCheck(t *testing.T) {
	orig := netlogsource.CheckBindPermissionFunc
	netlogsource.CheckBindPermissionFunc = func(port uint16) error {
		if port < 1024 {
			return ErrPrivilegedPortPermissionDenied
		}
		return nil
	}
	t.Cleanup(func() { netlogsource.CheckBindPermissionFunc = orig })

	_, err := NewPolicyFromProto(&policyv1.UdpLogSourcePolicy{
		Id:            "udp-priv",
		ListenAddress: "0.0.0.0:514",
	})
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrPrivilegedPortPermissionDenied))

	p, err := NewPolicyFromProto(&policyv1.UdpLogSourcePolicy{
		Id:            "udp-unpriv",
		ListenAddress: "0.0.0.0:1514",
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"0.0.0.0:1514"}, p.ListenAddresses())

	// Fault isolation in MakePolicySetFromProtos: unbindable policy fails open while valid policy survives.
	ps, err := googlepolicy.MakePolicySetFromProtos("projects/p/locations/l/policySets/ps", "rev-1", []proto.Message{
		&policyv1.UdpLogSourcePolicy{Id: "udp-priv", ListenAddress: "0.0.0.0:514"},
		&policyv1.UdpLogSourcePolicy{Id: "udp-unpriv", ListenAddress: "127.0.0.1:1514"},
	})
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrPrivilegedPortPermissionDenied))
	require.NotNil(t, ps)
	require.Len(t, ps.Policies, 1)
	assert.Contains(t, ps.Policies, "udp-unpriv")
	require.Len(t, ps.FailedPolicies, 1)
	assert.Equal(t, "udp-priv", ps.FailedPolicies[0].ID)
	assert.Equal(t, "policy_failed_validation", googlepolicy.ClassifyPolicyError(ps.FailedPolicies[0].Err))
}

func TestDefensiveClone(t *testing.T) {
	withAllowAllBindCheck(t)

	original := &policyv1.UdpLogSourcePolicy{
		Id:            "udp-clone",
		ListenAddress: "127.0.0.1:1514",
	}
	p, err := NewPolicyFromProto(original)
	require.NoError(t, err)

	original.Id = "mutated"
	original.ListenAddress = "10.0.0.1:9999"

	assert.Equal(t, "udp-clone", p.PolicyName())
	assert.Equal(t, []string{"127.0.0.1:1514"}, p.ListenAddresses())
}

func TestEvaluate(t *testing.T) {
	withAllowAllBindCheck(t)

	p, err := NewPolicyFromProto(&policyv1.UdpLogSourcePolicy{
		Id:            "udp-eval",
		ListenAddress: "[::ffff:127.0.0.1]:1514",
	})
	require.NoError(t, err)

	conf, err := p.Evaluate(context.Background())
	require.NoError(t, err)
	require.NotNil(t, conf)

	recName, err := SanitizeListenAddress("127.0.0.1:1514")
	require.NoError(t, err)
	recKey := ReceiverType + "/" + recName

	assert.Equal(t, []component.ID{component.MustNewIDWithName(ReceiverType, recName)}, p.LogReceiverIDs())
	assert.Equal(t, "127.0.0.1:1514", conf.Get("receivers::"+recKey+"::listen_address"))
	assert.Equal(t, true, conf.Get("receivers::"+recKey+"::one_log_per_packet"))
	assert.Equal(t, true, conf.Get("receivers::"+recKey+"::add_attributes"))
	assert.Equal(t, false, conf.Get("receivers::"+recKey+"::resolve_names"))

	ops, ok := conf.Get("receivers::" + recKey + "::operators").([]any)
	require.True(t, ok)
	assert.NotEmpty(t, ops)

	// Verify receiver key unmarshals cleanly into component.ID.
	sub, err := conf.Sub("receivers")
	require.NoError(t, err)
	var recMap map[component.ID]any
	require.NoError(t, sub.Unmarshal(&recMap))
	assert.Contains(t, recMap, component.MustNewIDWithName(ReceiverType, recName))
}

func TestMergeAndConsolidate(t *testing.T) {
	withAllowAllBindCheck(t)

	pLoopback, err := NewPolicyFromProto(&policyv1.UdpLogSourcePolicy{
		Id:            "udp-loopback",
		ListenAddress: "127.0.0.1:1514",
	})
	require.NoError(t, err)

	pMappedDup, err := NewPolicyFromProto(&policyv1.UdpLogSourcePolicy{
		Id:            "udp-mapped-dup",
		ListenAddress: "[::ffff:127.0.0.1]:1514",
	})
	require.NoError(t, err)

	pWildcardV4, err := NewPolicyFromProto(&policyv1.UdpLogSourcePolicy{
		Id:            "udp-v4-wild",
		ListenAddress: "0.0.0.0:1514",
	})
	require.NoError(t, err)

	pV6Loopback, err := NewPolicyFromProto(&policyv1.UdpLogSourcePolicy{
		Id:            "udp-v6-loopback",
		ListenAddress: "[::1]:1514",
	})
	require.NoError(t, err)

	pWildcardV6, err := NewPolicyFromProto(&policyv1.UdpLogSourcePolicy{
		Id:            "udp-v6-wild",
		ListenAddress: "[::]:1514",
	})
	require.NoError(t, err)

	pOtherPort, err := NewPolicyFromProto(&policyv1.UdpLogSourcePolicy{
		Id:            "udp-other-port",
		ListenAddress: "127.0.0.1:5514",
	})
	require.NoError(t, err)

	t.Run("deduplicates ipv4-mapped ipv6", func(t *testing.T) {
		merged, err := pLoopback.Consolidate([]googlepolicy.SourcePolicy{pLoopback, pMappedDup})
		require.NoError(t, err)
		up := merged.(*Policy)
		assert.Equal(t, []string{"127.0.0.1:1514"}, up.ListenAddresses())
		assert.Len(t, up.LogReceiverIDs(), 1)
	})

	t.Run("ipv4 wildcard subsumes specific ipv4 and merges with ipv6 on same port", func(t *testing.T) {
		mergedV4Only, err := pLoopback.Consolidate([]googlepolicy.SourcePolicy{pLoopback, pWildcardV4, pOtherPort})
		require.NoError(t, err)
		upV4 := mergedV4Only.(*Policy)
		assert.Equal(t, []string{"0.0.0.0:1514", "127.0.0.1:5514"}, upV4.ListenAddresses())
		assert.Nil(t, upV4.Proto(), "consolidated policy should not return a lossy single-address proto")
		assert.Nil(t, (*Policy)(nil).Proto())

		mergedDualStack, err := pLoopback.Consolidate([]googlepolicy.SourcePolicy{pLoopback, pWildcardV4, pV6Loopback, pOtherPort})
		require.NoError(t, err)
		upDual := mergedDualStack.(*Policy)
		assert.Equal(t, []string{"127.0.0.1:5514", "[::]:1514"}, upDual.ListenAddresses())
	})

	t.Run("ipv6 wildcard subsumes ipv4 and ipv6 on same port and is order-independent", func(t *testing.T) {
		merged1, err := pLoopback.Consolidate([]googlepolicy.SourcePolicy{pLoopback, pWildcardV4, pV6Loopback, pWildcardV6, pOtherPort})
		require.NoError(t, err)
		merged2, err := pWildcardV6.Consolidate([]googlepolicy.SourcePolicy{pOtherPort, pWildcardV6, pV6Loopback, pWildcardV4, pLoopback})
		require.NoError(t, err)

		assert.Equal(t, []string{"127.0.0.1:5514", "[::]:1514"}, merged1.(*Policy).ListenAddresses())
		assert.Equal(t, merged1.(*Policy).ListenAddresses(), merged2.(*Policy).ListenAddresses())
		assert.Equal(t, merged1.LogReceiverIDs(), merged2.LogReceiverIDs())
	})

	t.Run("rejects nil and invalid policies in consolidate", func(t *testing.T) {
		_, err := pLoopback.Consolidate([]googlepolicy.SourcePolicy{nil})
		require.Error(t, err)
		assert.True(t, errors.Is(err, ErrNilProto))

		bad := &Policy{proto: &policyv1.UdpLogSourcePolicy{Id: ""}}
		_, err = pLoopback.Consolidate([]googlepolicy.SourcePolicy{bad})
		require.Error(t, err)
		assert.True(t, errors.Is(err, ErrMissingID))

		_, err = bad.Consolidate([]googlepolicy.SourcePolicy{pLoopback})
		require.Error(t, err)
		assert.True(t, errors.Is(err, ErrMissingID))
	})

	t.Run("merge empty and single", func(t *testing.T) {
		got, err := Merge()
		require.NoError(t, err)
		assert.Nil(t, got)

		got, err = Merge(pLoopback)
		require.NoError(t, err)
		assert.Equal(t, pLoopback, got)
	})
}

func TestRegistryLoading_ProtoJSONAndUnknownFields(t *testing.T) {
	withAllowAllBindCheck(t)

	// Load via authored JSON map.
	pol, err := googlepolicy.LoadPolicy(PolicyType, map[string]any{
		"type":           PolicyType,
		"id":             "udp-json",
		"listen_address": "127.0.0.1:1514",
	})
	require.NoError(t, err)
	assert.Equal(t, "udp-json", pol.PolicyName())
	assert.Equal(t, []string{"127.0.0.1:1514"}, pol.(*Policy).ListenAddresses())

	// Reject unknown field in authored JSON map.
	_, err = googlepolicy.LoadPolicy(PolicyType, map[string]any{
		"type":           PolicyType,
		"id":             "udp-unknown-json",
		"listen_address": "127.0.0.1:1514",
		"unknown_field":  true,
	})
	require.Error(t, err)

	// Reject unknown wire field in protobuf.
	pb := &policyv1.UdpLogSourcePolicy{
		Id:            "udp-unknown-proto",
		ListenAddress: "127.0.0.1:1514",
	}
	wireBytes, err := proto.Marshal(pb)
	require.NoError(t, err)
	wireBytes = protowire.AppendTag(wireBytes, 99, protowire.VarintType)
	wireBytes = protowire.AppendVarint(wireBytes, 1)

	pbWithUnknown := &policyv1.UdpLogSourcePolicy{}
	require.NoError(t, proto.Unmarshal(wireBytes, pbWithUnknown))

	_, err = googlepolicy.LoadPolicyFromProto(pbWithUnknown)
	require.Error(t, err)
	assert.True(t, errors.Is(err, googlepolicy.ErrPolicyUnknownFields))
}
