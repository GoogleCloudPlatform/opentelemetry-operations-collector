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

// Package otlpsource compiles and evaluates OtlpSourcePolicy configurations.
// It translates OtlpSourcePolicy definitions into a single shared plaintext
// OpenTelemetry Collector otlp receiver bound strictly to IPv4 loopback.
package otlpsource

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/internal/netlogsource"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/confmap"
	"google.golang.org/protobuf/proto"
)

const (
	// PolicyType is the registered policy type identifier for OTLP source policies.
	PolicyType = "otlp_source"
	// ReceiverType is the canonical OpenTelemetry Collector receiver type synthesized by this policy.
	ReceiverType = "otlp"

	// DefaultGRPCPort is the loopback TCP port for OTLP/gRPC reception.
	DefaultGRPCPort uint16 = 4317
	// DefaultHTTPPort is the loopback TCP port for OTLP/HTTP reception.
	DefaultHTTPPort uint16 = 4318

	// DefaultGRPCEndpoint is the IPv4 loopback endpoint for OTLP/gRPC reception.
	DefaultGRPCEndpoint = "127.0.0.1:4317"
	// DefaultHTTPEndpoint is the IPv4 loopback endpoint for OTLP/HTTP reception.
	DefaultHTTPEndpoint = "127.0.0.1:4318"
)

var receiverID = component.MustNewIDWithName(ReceiverType, "googlecontrolplane")

var (
	// ErrNilProto is returned when a nil OtlpSourcePolicy protobuf is provided.
	ErrNilProto = errors.New("otlp source policy proto cannot be nil")
	// ErrMissingID is returned when the policy ID is empty or whitespace-only.
	ErrMissingID = errors.New("otlp source policy id cannot be empty")
	// ErrPrivilegedPortPermissionDenied is returned when binding a privileged port without required OS capability.
	ErrPrivilegedPortPermissionDenied = netlogsource.ErrPrivilegedPortPermissionDenied
	// ErrEndpointUnavailable is returned when a required OTLP loopback endpoint cannot be bound.
	ErrEndpointUnavailable = errors.New("otlp source policy endpoint is unavailable")
)

var (
	probeMu       sync.Mutex
	listenTCPFunc = func(ctx context.Context, addr string) (net.Listener, error) {
		var lc net.ListenConfig
		return lc.Listen(ctx, "tcp4", addr)
	}
)

var driver = &googlepolicy.ProtoDriver[*policyv1.OtlpSourcePolicy]{
	Class: googlepolicy.PolicyClassSource,
	New: func(pb *policyv1.OtlpSourcePolicy) (googlepolicy.Policy, error) {
		return NewPolicyFromProto(pb)
	},
}

func init() {
	if err := googlepolicy.RegisterPolicyDriver(PolicyType, driver); err != nil {
		panic(err)
	}
}

// Policy represents a compiled, validated OtlpSourcePolicy ready for evaluation
// into Collector configuration.
type Policy struct {
	proto *policyv1.OtlpSourcePolicy
}

var (
	_ googlepolicy.Policy                     = (*Policy)(nil)
	_ googlepolicy.ComponentPolicy            = (*Policy)(nil)
	_ googlepolicy.SourcePolicy               = (*Policy)(nil)
	_ googlepolicy.ConsolidatableSourcePolicy = (*Policy)(nil)
)

// NewPolicyFromProto validates and compiles an OtlpSourcePolicy protobuf into a Policy.
// It defensively clones the input proto to prevent mutation by callers.
func NewPolicyFromProto(pb *policyv1.OtlpSourcePolicy) (*Policy, error) {
	if pb == nil {
		return nil, ErrNilProto
	}
	p := &Policy{proto: proto.Clone(pb).(*policyv1.OtlpSourcePolicy)}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return p, nil
}

// PolicyName returns the policy ID.
func (p *Policy) PolicyName() string {
	if p == nil || p.proto == nil {
		return ""
	}
	return p.proto.GetId()
}

// PolicyType returns the registered policy type identifier ("otlp_source").
func (p *Policy) PolicyType() string {
	return PolicyType
}

// PolicyClass returns googlepolicy.PolicyClassSource.
func (p *Policy) PolicyClass() googlepolicy.PolicyClass {
	return googlepolicy.PolicyClassSource
}

// Proto returns the underlying protobuf message for this policy.
func (p *Policy) Proto() proto.Message {
	if p == nil || p.proto == nil {
		return nil
	}
	return p.proto
}

// Validate checks that the policy proto is non-nil, carries no unknown fields,
// specifies a non-empty, non-whitespace ID, and passes host bind-permission checks
// for both OTLP loopback ports.
func (p *Policy) Validate() error {
	if p == nil || p.proto == nil {
		return ErrNilProto
	}
	if len(p.proto.ProtoReflect().GetUnknown()) > 0 {
		return fmt.Errorf("%w in %s", googlepolicy.ErrPolicyUnknownFields, p.proto.ProtoReflect().Descriptor().FullName())
	}
	if strings.TrimSpace(p.proto.GetId()) == "" {
		return ErrMissingID
	}
	if err := netlogsource.CheckBindPermission(DefaultGRPCPort); err != nil {
		return err
	}
	if err := netlogsource.CheckBindPermission(DefaultHTTPPort); err != nil {
		return err
	}
	return nil
}

// ProbeEndpoints performs a first-activation check that both IPv4 loopback OTLP
// endpoints can be bound on this host, immediately releasing each probe socket.
// Callers must only invoke ProbeEndpoints when the collector does not already own
// otlp/googlecontrolplane.
func (p *Policy) ProbeEndpoints(ctx context.Context) error {
	if err := p.Validate(); err != nil {
		return fmt.Errorf("policy %q failed validation: %w", p.PolicyName(), err)
	}
	if ctx == nil {
		ctx = context.Background()
	}

	probeMu.Lock()
	defer probeMu.Unlock()

	for _, endpoint := range []string{DefaultGRPCEndpoint, DefaultHTTPEndpoint} {
		ln, err := listenTCPFunc(ctx, endpoint)
		if err != nil {
			return fmt.Errorf("%w: %s: %w", ErrEndpointUnavailable, endpoint, err)
		}
		_ = ln.Close()
	}
	return nil
}

// Consolidate implements googlepolicy.ConsolidatableSourcePolicy.
// Multiple valid OtlpSourcePolicy instances deduplicate into a single shared
// otlp/googlecontrolplane receiver in an order-independent, idempotent way,
// selecting the lexicographically smallest policy ID.
func (p *Policy) Consolidate(policies []googlepolicy.SourcePolicy) (googlepolicy.SourcePolicy, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if len(policies) == 0 || (len(policies) == 1 && policies[0] == p) {
		return p, nil
	}

	selected := p
	for _, sp := range policies {
		if sp == nil {
			return nil, ErrNilProto
		}
		op, ok := sp.(*Policy)
		if !ok {
			return nil, fmt.Errorf("cannot consolidate policy of type %T into otlp source policy", sp)
		}
		if err := op.Validate(); err != nil {
			return nil, fmt.Errorf("cannot consolidate invalid policy %q: %w", op.PolicyName(), err)
		}
		if op.PolicyName() < selected.PolicyName() {
			selected = op
		}
	}
	return NewPolicyFromProto(selected.proto)
}

// Evaluate produces the confmap for the shared otlp/googlecontrolplane receiver
// listening plaintext on IPv4 loopback for gRPC and HTTP.
func (p *Policy) Evaluate(_ context.Context) (*confmap.Conf, error) {
	if err := p.Validate(); err != nil {
		return nil, fmt.Errorf("policy %q failed validation: %w", p.PolicyName(), err)
	}

	cfg := map[string]any{
		"receivers": map[string]any{
			receiverID.String(): map[string]any{
				"protocols": map[string]any{
					"grpc": map[string]any{
						"endpoint": DefaultGRPCEndpoint,
					},
					"http": map[string]any{
						"endpoint": DefaultHTTPEndpoint,
					},
				},
			},
		},
	}
	return confmap.NewFromStringMap(cfg), nil
}

// LogReceiverIDs returns the shared OTLP receiver component ID for logs.
func (p *Policy) LogReceiverIDs() []component.ID {
	return []component.ID{receiverID}
}

// MetricReceiverIDs returns the shared OTLP receiver component ID for metrics.
func (p *Policy) MetricReceiverIDs() []component.ID {
	return []component.ID{receiverID}
}

// TraceReceiverIDs returns the shared OTLP receiver component ID for traces.
func (p *Policy) TraceReceiverIDs() []component.ID {
	return []component.ID{receiverID}
}
