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

package otlpsource

import (
	"context"
	"errors"
	"net"
	"testing"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/internal/netlogsource"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/confmap"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

func withAllowAllBindCheck(t *testing.T) {
	t.Helper()
	orig := netlogsource.CheckBindPermissionFunc
	netlogsource.CheckBindPermissionFunc = func(uint16) error { return nil }
	t.Cleanup(func() { netlogsource.CheckBindPermissionFunc = orig })
}

type otherSourcePolicy struct{}

func (otherSourcePolicy) PolicyName() string { return "other" }
func (otherSourcePolicy) PolicyType() string { return "other" }
func (otherSourcePolicy) PolicyClass() googlepolicy.PolicyClass {
	return googlepolicy.PolicyClassSource
}
func (otherSourcePolicy) Validate() error                                 { return nil }
func (otherSourcePolicy) Evaluate(context.Context) (*confmap.Conf, error) { return confmap.New(), nil }
func (otherSourcePolicy) LogReceiverIDs() []component.ID                  { return nil }
func (otherSourcePolicy) MetricReceiverIDs() []component.ID               { return nil }
func (otherSourcePolicy) TraceReceiverIDs() []component.ID                { return nil }

func protoWithUnknownField(t *testing.T, id string) *policyv1.OtlpSourcePolicy {
	t.Helper()
	raw, err := proto.Marshal(&policyv1.OtlpSourcePolicy{Id: id})
	require.NoError(t, err)
	raw = protowire.AppendTag(raw, 99, protowire.VarintType)
	raw = protowire.AppendVarint(raw, 1)

	pb := &policyv1.OtlpSourcePolicy{}
	require.NoError(t, proto.Unmarshal(raw, pb))
	return pb
}

func TestPolicy_Validation(t *testing.T) {
	withAllowAllBindCheck(t)

	tests := []struct {
		name    string
		proto   *policyv1.OtlpSourcePolicy
		wantErr error
	}{
		{
			name:    "nil proto",
			proto:   nil,
			wantErr: ErrNilProto,
		},
		{
			name:    "empty id",
			proto:   &policyv1.OtlpSourcePolicy{},
			wantErr: ErrMissingID,
		},
		{
			name:    "ascii whitespace id",
			proto:   &policyv1.OtlpSourcePolicy{Id: " \t\n\r\v "},
			wantErr: ErrMissingID,
		},
		{
			name:    "unicode whitespace id",
			proto:   &policyv1.OtlpSourcePolicy{Id: "\u00a0\u2003\u0085"},
			wantErr: ErrMissingID,
		},
		{
			name:    "unknown wire field",
			proto:   protoWithUnknownField(t, "otlp-unknown"),
			wantErr: googlepolicy.ErrPolicyUnknownFields,
		},
		{
			name:    "unknown wire field with empty id reports unknown field",
			proto:   protoWithUnknownField(t, ""),
			wantErr: googlepolicy.ErrPolicyUnknownFields,
		},
		{
			name:  "valid policy",
			proto: &policyv1.OtlpSourcePolicy{Id: "local-otlp"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pol, err := NewPolicyFromProto(tc.proto)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				assert.Nil(t, pol)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, pol)
			assert.Equal(t, tc.proto.GetId(), pol.PolicyName())
			assert.Equal(t, PolicyType, pol.PolicyType())
			assert.Equal(t, googlepolicy.PolicyClassSource, pol.PolicyClass())
			assert.True(t, proto.Equal(tc.proto, pol.Proto()))
		})
	}
}

func TestPolicy_DefensiveCloneAndNilReceivers(t *testing.T) {
	withAllowAllBindCheck(t)

	var nilPol *Policy
	assert.Empty(t, nilPol.PolicyName())
	assert.Nil(t, nilPol.Proto())
	assert.ErrorIs(t, nilPol.Validate(), ErrNilProto)

	emptyPol := &Policy{}
	assert.Empty(t, emptyPol.PolicyName())
	assert.Nil(t, emptyPol.Proto())
	assert.ErrorIs(t, emptyPol.Validate(), ErrNilProto)

	src := &policyv1.OtlpSourcePolicy{Id: "original"}
	pol, err := NewPolicyFromProto(src)
	require.NoError(t, err)

	src.Id = "mutated"
	assert.Equal(t, "original", pol.PolicyName())
}

func TestPolicy_ReceiverIDs(t *testing.T) {
	withAllowAllBindCheck(t)

	pol, err := NewPolicyFromProto(&policyv1.OtlpSourcePolicy{Id: "otlp-test"})
	require.NoError(t, err)

	want := []component.ID{component.MustNewIDWithName(ReceiverType, "googlecontrolplane")}
	assert.Equal(t, want, pol.LogReceiverIDs())
	assert.Equal(t, want, pol.MetricReceiverIDs())
	assert.Equal(t, want, pol.TraceReceiverIDs())
}

func TestPolicy_Evaluate(t *testing.T) {
	withAllowAllBindCheck(t)

	pol, err := NewPolicyFromProto(&policyv1.OtlpSourcePolicy{Id: "otlp-local"})
	require.NoError(t, err)

	conf, err := pol.Evaluate(context.Background())
	require.NoError(t, err)
	require.NotNil(t, conf)

	assert.Equal(t, map[string]any{
		"receivers": map[string]any{
			"otlp/googlecontrolplane": map[string]any{
				"protocols": map[string]any{
					"grpc": map[string]any{
						"endpoint": "127.0.0.1:4317",
					},
					"http": map[string]any{
						"endpoint": "127.0.0.1:4318",
					},
				},
			},
		},
	}, conf.ToStringMap())
}

func TestPolicy_Evaluate_Invalid(t *testing.T) {
	withAllowAllBindCheck(t)

	conf, err := (&Policy{proto: &policyv1.OtlpSourcePolicy{Id: "   "}}).Evaluate(context.Background())
	require.ErrorIs(t, err, ErrMissingID)
	assert.Nil(t, conf)

	conf, err = (*Policy)(nil).Evaluate(context.Background())
	require.ErrorIs(t, err, ErrNilProto)
	assert.Nil(t, conf)
}

func TestDriver_RegistryAndLoad(t *testing.T) {
	withAllowAllBindCheck(t)

	t.Run("load valid raw map", func(t *testing.T) {
		p, err := googlepolicy.LoadPolicy(PolicyType, map[string]any{
			"type": PolicyType,
			"id":   "my-otlp",
		})
		require.NoError(t, err)
		assert.Equal(t, "my-otlp", p.PolicyName())
		assert.Equal(t, PolicyType, p.PolicyType())
		assert.Equal(t, googlepolicy.PolicyClassSource, p.PolicyClass())
	})

	t.Run("load valid proto via registry", func(t *testing.T) {
		p, err := googlepolicy.LoadPolicyFromProto(&policyv1.OtlpSourcePolicy{Id: "proto-otlp"})
		require.NoError(t, err)
		assert.Equal(t, "proto-otlp", p.PolicyName())
	})

	t.Run("reject missing and whitespace id via registry", func(t *testing.T) {
		for _, raw := range []map[string]any{
			nil,
			{},
			{"id": ""},
			{"id": " \t "},
		} {
			p, err := googlepolicy.LoadPolicy(PolicyType, raw)
			require.ErrorIs(t, err, ErrMissingID)
			require.ErrorIs(t, err, googlepolicy.ErrPolicyFailedValidation)
			assert.Nil(t, p)
		}
	})

	t.Run("reject unknown JSON field", func(t *testing.T) {
		p, err := googlepolicy.LoadPolicy(PolicyType, map[string]any{
			"id":            "otlp-extra",
			"future_option": true,
		})
		require.Error(t, err)
		assert.Nil(t, p)
	})

	t.Run("reject unknown proto wire field", func(t *testing.T) {
		p, err := googlepolicy.LoadPolicyFromProto(protoWithUnknownField(t, "otlp-extra"))
		require.ErrorIs(t, err, googlepolicy.ErrPolicyUnknownFields)
		require.ErrorIs(t, err, googlepolicy.ErrPolicyFailedValidation)
		assert.Nil(t, p)
	})

	t.Run("identical duplicate policy IDs deduplicate", func(t *testing.T) {
		raw := map[string]any{"type": PolicyType, "id": "otlp-dup"}
		ps, err := googlepolicy.MakePolicySet("rev-same", []map[string]any{raw, raw})
		require.NoError(t, err)
		assert.Len(t, ps.Policies, 1)
	})
}

func TestPolicy_Consolidate(t *testing.T) {
	withAllowAllBindCheck(t)

	pA, err := NewPolicyFromProto(&policyv1.OtlpSourcePolicy{Id: "otlp-a"})
	require.NoError(t, err)
	pB, err := NewPolicyFromProto(&policyv1.OtlpSourcePolicy{Id: "otlp-b"})
	require.NoError(t, err)
	pC, err := NewPolicyFromProto(&policyv1.OtlpSourcePolicy{Id: "otlp-c"})
	require.NoError(t, err)

	t.Run("empty and single self return receiver", func(t *testing.T) {
		res, err := pA.Consolidate(nil)
		require.NoError(t, err)
		assert.Equal(t, pA, res)

		res, err = pA.Consolidate([]googlepolicy.SourcePolicy{pA})
		require.NoError(t, err)
		assert.Equal(t, pA, res)
	})

	t.Run("order-independent and idempotent across permutations", func(t *testing.T) {
		r1, err := pC.Consolidate([]googlepolicy.SourcePolicy{pC, pA, pB})
		require.NoError(t, err)
		r2, err := pB.Consolidate([]googlepolicy.SourcePolicy{pB, pC, pA})
		require.NoError(t, err)
		r3, err := pB.Consolidate([]googlepolicy.SourcePolicy{pA, pC})
		require.NoError(t, err)

		for _, r := range []googlepolicy.SourcePolicy{r1, r2, r3} {
			assert.Equal(t, "otlp-a", r.PolicyName())
			conf, evalErr := r.Evaluate(context.Background())
			require.NoError(t, evalErr)
			assert.Equal(t, DefaultGRPCEndpoint, conf.Get("receivers::otlp/googlecontrolplane::protocols::grpc::endpoint"))
			assert.Equal(t, DefaultHTTPEndpoint, conf.Get("receivers::otlp/googlecontrolplane::protocols::http::endpoint"))
		}

		idem, err := r1.(googlepolicy.ConsolidatableSourcePolicy).Consolidate([]googlepolicy.SourcePolicy{r1, pA, pB})
		require.NoError(t, err)
		assert.Equal(t, "otlp-a", idem.PolicyName())
	})

	t.Run("errors on invalid receiver, nil element, wrong type, or invalid element", func(t *testing.T) {
		_, err := (*Policy)(nil).Consolidate(nil)
		require.ErrorIs(t, err, ErrNilProto)

		_, err = (&Policy{}).Consolidate([]googlepolicy.SourcePolicy{pA})
		require.ErrorIs(t, err, ErrNilProto)

		_, err = (&Policy{proto: &policyv1.OtlpSourcePolicy{Id: " "}}).Consolidate(nil)
		require.ErrorIs(t, err, ErrMissingID)

		_, err = pA.Consolidate([]googlepolicy.SourcePolicy{pA, nil})
		require.ErrorIs(t, err, ErrNilProto)

		var typedNil *Policy
		_, err = pA.Consolidate([]googlepolicy.SourcePolicy{pA, typedNil})
		require.ErrorIs(t, err, ErrNilProto)

		_, err = pA.Consolidate([]googlepolicy.SourcePolicy{pA, otherSourcePolicy{}})
		require.Error(t, err)

		_, err = pA.Consolidate([]googlepolicy.SourcePolicy{pA, &Policy{proto: &policyv1.OtlpSourcePolicy{Id: "\t"}}})
		require.ErrorIs(t, err, ErrMissingID)

		_, err = pA.Consolidate([]googlepolicy.SourcePolicy{pA, &Policy{proto: protoWithUnknownField(t, "bad")}})
		require.ErrorIs(t, err, googlepolicy.ErrPolicyUnknownFields)
	})
}

func TestPolicy_CheckBindPermission(t *testing.T) {
	for _, tc := range []struct {
		name       string
		deniedPort uint16
	}{
		{name: "grpc port denied", deniedPort: DefaultGRPCPort},
		{name: "http port denied", deniedPort: DefaultHTTPPort},
	} {
		t.Run(tc.name, func(t *testing.T) {
			orig := netlogsource.CheckBindPermissionFunc
			netlogsource.CheckBindPermissionFunc = func(port uint16) error {
				if port == tc.deniedPort {
					return ErrPrivilegedPortPermissionDenied
				}
				return nil
			}
			t.Cleanup(func() { netlogsource.CheckBindPermissionFunc = orig })

			pol, err := NewPolicyFromProto(&policyv1.OtlpSourcePolicy{Id: "otlp-priv"})
			require.ErrorIs(t, err, ErrPrivilegedPortPermissionDenied)
			assert.Nil(t, pol)

			loaded, err := googlepolicy.LoadPolicyFromProto(&policyv1.OtlpSourcePolicy{Id: "otlp-priv"})
			require.ErrorIs(t, err, ErrPrivilegedPortPermissionDenied)
			require.ErrorIs(t, err, googlepolicy.ErrPolicyFailedValidation)
			assert.Equal(t, "policy_failed_validation", googlepolicy.ClassifyPolicyError(err))
			assert.Nil(t, loaded)
		})
	}
}

type noopListener struct{}

func (noopListener) Accept() (net.Conn, error) { return nil, errors.New("closed") }
func (noopListener) Close() error              { return nil }
func (noopListener) Addr() net.Addr            { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

func TestPolicy_ProbeEndpoints(t *testing.T) {
	withAllowAllBindCheck(t)

	pol, err := NewPolicyFromProto(&policyv1.OtlpSourcePolicy{Id: "otlp-probe"})
	require.NoError(t, err)

	t.Run("invalid receiver returns validation error without dialing", func(t *testing.T) {
		orig := listenTCPFunc
		called := false
		listenTCPFunc = func(context.Context, string) (net.Listener, error) {
			called = true
			return noopListener{}, nil
		}
		t.Cleanup(func() { listenTCPFunc = orig })

		err := (*Policy)(nil).ProbeEndpoints(context.Background())
		require.ErrorIs(t, err, ErrNilProto)
		assert.False(t, called)
	})

	t.Run("probes both endpoints when available", func(t *testing.T) {
		orig := listenTCPFunc
		var probed []string
		listenTCPFunc = func(_ context.Context, addr string) (net.Listener, error) {
			probed = append(probed, addr)
			return noopListener{}, nil
		}
		t.Cleanup(func() { listenTCPFunc = orig })

		require.NoError(t, pol.ProbeEndpoints(context.Background()))
		assert.Equal(t, []string{DefaultGRPCEndpoint, DefaultHTTPEndpoint}, probed)
	})

	t.Run("fails when grpc endpoint unavailable", func(t *testing.T) {
		orig := listenTCPFunc
		listenTCPFunc = func(_ context.Context, addr string) (net.Listener, error) {
			if addr == DefaultGRPCEndpoint {
				return nil, errors.New("address already in use")
			}
			return noopListener{}, nil
		}
		t.Cleanup(func() { listenTCPFunc = orig })

		err := pol.ProbeEndpoints(context.Background())
		require.ErrorIs(t, err, ErrEndpointUnavailable)
		assert.Contains(t, err.Error(), DefaultGRPCEndpoint)
	})

	t.Run("fails when http endpoint unavailable", func(t *testing.T) {
		orig := listenTCPFunc
		listenTCPFunc = func(_ context.Context, addr string) (net.Listener, error) {
			if addr == DefaultHTTPEndpoint {
				return nil, errors.New("address already in use")
			}
			return noopListener{}, nil
		}
		t.Cleanup(func() { listenTCPFunc = orig })

		err := pol.ProbeEndpoints(context.Background())
		require.ErrorIs(t, err, ErrEndpointUnavailable)
		assert.Contains(t, err.Error(), DefaultHTTPEndpoint)
	})

	t.Run("real loopback socket conflict detected on both endpoints", func(t *testing.T) {
		allocAddr := func() string {
			t.Helper()
			ln, err := net.Listen("tcp4", "127.0.0.1:0")
			require.NoError(t, err)
			addr := ln.Addr().String()
			require.NoError(t, ln.Close())
			return addr
		}
		epGRPC := allocAddr()
		epHTTP := allocAddr()

		orig := listenTCPFunc
		listenTCPFunc = func(ctx context.Context, addr string) (net.Listener, error) {
			switch addr {
			case DefaultGRPCEndpoint:
				addr = epGRPC
			case DefaultHTTPEndpoint:
				addr = epHTTP
			}
			return orig(ctx, addr)
		}
		t.Cleanup(func() { listenTCPFunc = orig })

		for _, tc := range []struct {
			logicalAddr string
			bindAddr    string
		}{
			{logicalAddr: DefaultGRPCEndpoint, bindAddr: epGRPC},
			{logicalAddr: DefaultHTTPEndpoint, bindAddr: epHTTP},
		} {
			ln, listenErr := net.Listen("tcp4", tc.bindAddr)
			require.NoError(t, listenErr)

			err := pol.ProbeEndpoints(context.Background())
			require.NoError(t, ln.Close())

			require.ErrorIs(t, err, ErrEndpointUnavailable)
			assert.Contains(t, err.Error(), tc.logicalAddr)
		}
		require.NoError(t, pol.ProbeEndpoints(context.Background()))
	})
}
