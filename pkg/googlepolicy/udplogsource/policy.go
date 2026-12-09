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

// Package udplogsource compiles and evaluates UdpLogSourcePolicy configurations.
// It translates UdpLogSourcePolicy definitions into OpenTelemetry Collector
// udplog receiver configurations with reverse DNS disabled and normalized
// OpenTelemetry socket network attributes.
package udplogsource

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/internal/netlogsource"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/confmap"
	"google.golang.org/protobuf/proto"
)

const (
	// PolicyType is the registered policy type identifier for UDP log source policies.
	PolicyType = "udp_log_source"
	// ReceiverType is the canonical OpenTelemetry Collector receiver type synthesized by this policy.
	ReceiverType = "udp_log"

	consolidatedPolicyID = "udp_log_consolidated"
)

var (
	// ErrNilProto is returned when a nil UdpLogSourcePolicy protobuf is provided.
	ErrNilProto = errors.New("udp log source policy proto cannot be nil")
	// ErrMissingID is returned when the policy ID is empty or whitespace-only.
	ErrMissingID = errors.New("udp log source policy id cannot be empty")
	// ErrMissingListenAddress is returned when listen_address is empty.
	ErrMissingListenAddress = netlogsource.ErrMissingListenAddress
	// ErrInvalidListenAddress is returned when listen_address is not a valid explicit IPv4:port or [IPv6]:port literal.
	ErrInvalidListenAddress = netlogsource.ErrInvalidListenAddress
	// ErrPrivilegedPortPermissionDenied is returned when binding a privileged port without required OS capability.
	ErrPrivilegedPortPermissionDenied = netlogsource.ErrPrivilegedPortPermissionDenied
)

// driver loads a UdpLogSourcePolicy from either shape it can arrive in: the proto
// a control plane sends, or the map an authored config decodes to.
var driver = &googlepolicy.ProtoDriver[*policyv1.UdpLogSourcePolicy]{
	Class: googlepolicy.PolicyClassSource,
	New: func(pb *policyv1.UdpLogSourcePolicy) (googlepolicy.Policy, error) {
		return NewPolicyFromProto(pb)
	},
}

func init() {
	if err := googlepolicy.RegisterPolicyDriver(PolicyType, driver); err != nil {
		panic(err)
	}
}

// Policy represents a compiled, validated UdpLogSourcePolicy (or a consolidated
// set of multiple UdpLogSourcePolicy instances) ready for evaluation into
// Collector configuration.
type Policy struct {
	id        string
	proto     *policyv1.UdpLogSourcePolicy
	listeners []netip.AddrPort
}

var (
	_ googlepolicy.Policy                     = (*Policy)(nil)
	_ googlepolicy.ComponentPolicy            = (*Policy)(nil)
	_ googlepolicy.SourcePolicy               = (*Policy)(nil)
	_ googlepolicy.ConsolidatableSourcePolicy = (*Policy)(nil)
)

// NewPolicyFromProto validates and compiles a UdpLogSourcePolicy protobuf into a Policy.
// It defensively clones the input proto to prevent concurrent mutation by callers.
func NewPolicyFromProto(pb *policyv1.UdpLogSourcePolicy) (*Policy, error) {
	if pb == nil {
		return nil, ErrNilProto
	}
	cloned := proto.Clone(pb).(*policyv1.UdpLogSourcePolicy)
	ap, err := netlogsource.ParseListenAddress(cloned.GetListenAddress())
	if err != nil {
		// Validate ID first when both are empty so missing ID reports ErrMissingID consistently.
		if strings.TrimSpace(cloned.GetId()) == "" {
			return nil, ErrMissingID
		}
		return nil, err
	}
	p := &Policy{
		id:        cloned.GetId(),
		proto:     cloned,
		listeners: []netip.AddrPort{ap},
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return p, nil
}

// SanitizeListenAddress validates and converts a listen_address literal into its
// deterministic OpenTelemetry component ID name suffix (for example
// "googlecontrolplane_v4_127_0_0_1_1514").
func SanitizeListenAddress(raw string) (string, error) {
	ap, err := netlogsource.ParseListenAddress(raw)
	if err != nil {
		return "", err
	}
	return netlogsource.ReceiverName(ap), nil
}

// PolicyName returns the unique identifier of the policy.
func (p *Policy) PolicyName() string {
	if p == nil {
		return ""
	}
	if p.proto != nil {
		return p.proto.GetId()
	}
	return p.id
}

// PolicyType returns the registered policy type identifier ("udp_log_source").
func (p *Policy) PolicyType() string {
	return PolicyType
}

// PolicyClass returns googlepolicy.PolicyClassSource.
func (p *Policy) PolicyClass() googlepolicy.PolicyClass {
	return googlepolicy.PolicyClassSource
}

// Proto returns the underlying protobuf message for a single-policy instance,
// or nil for a nil receiver or a synthetic consolidated policy (which has no
// single-message protobuf representation because UdpLogSourcePolicy carries a
// singular listen_address).
func (p *Policy) Proto() proto.Message {
	if p == nil || p.proto == nil {
		return nil
	}
	return p.proto
}

// Validate checks the policy ID, listen address(es), and host bind permissions.
func (p *Policy) Validate() error {
	if p == nil || (p.proto == nil && len(p.listeners) == 0) {
		return ErrNilProto
	}
	if strings.TrimSpace(p.PolicyName()) == "" {
		return ErrMissingID
	}
	if len(p.listeners) > 0 {
		for _, ap := range p.listeners {
			if !ap.IsValid() || ap.Port() == 0 {
				return fmt.Errorf("%w: invalid canonical listener %q", ErrInvalidListenAddress, ap.String())
			}
			if err := netlogsource.CheckBindPermission(ap.Port()); err != nil {
				return err
			}
		}
		return nil
	}
	ap, err := netlogsource.ParseListenAddress(p.proto.GetListenAddress())
	if err != nil {
		return err
	}
	return netlogsource.CheckBindPermission(ap.Port())
}

func (p *Policy) resolvedListeners() ([]netip.AddrPort, error) {
	if p == nil || (p.proto == nil && len(p.listeners) == 0) {
		return nil, ErrNilProto
	}
	if len(p.listeners) > 0 {
		return slices.Clone(p.listeners), nil
	}
	ap, err := netlogsource.ParseListenAddress(p.proto.GetListenAddress())
	if err != nil {
		return nil, err
	}
	return []netip.AddrPort{ap}, nil
}

// ListenAddresses returns the canonical, deduplicated, deterministically sorted
// listen addresses configured for this policy.
func (p *Policy) ListenAddresses() []string {
	listeners, err := p.resolvedListeners()
	if err != nil || len(listeners) == 0 {
		return nil
	}
	out := make([]string, len(listeners))
	for i, ap := range listeners {
		out[i] = ap.String()
	}
	return out
}

// LogReceiverIDs returns the deterministic component IDs of udplog receivers
// synthesized by this policy.
func (p *Policy) LogReceiverIDs() []component.ID {
	listeners, err := p.resolvedListeners()
	if err != nil || len(listeners) == 0 {
		return nil
	}
	ids := make([]component.ID, len(listeners))
	for i, ap := range listeners {
		ids[i] = component.MustNewIDWithName(ReceiverType, netlogsource.ReceiverName(ap))
	}
	slices.SortFunc(ids, func(a, b component.ID) int {
		return strings.Compare(a.Name(), b.Name())
	})
	return ids
}

// MetricReceiverIDs returns nil because UdpLogSourcePolicy only produces log receivers.
func (p *Policy) MetricReceiverIDs() []component.ID {
	return nil
}

// TraceReceiverIDs returns nil because UdpLogSourcePolicy only produces log receivers.
func (p *Policy) TraceReceiverIDs() []component.ID {
	return nil
}

// Evaluate produces the confmap for all synthesized udplog receivers.
func (p *Policy) Evaluate(_ context.Context) (*confmap.Conf, error) {
	if err := p.Validate(); err != nil {
		return nil, fmt.Errorf("policy %q failed validation: %w", p.PolicyName(), err)
	}
	listeners, err := p.resolvedListeners()
	if err != nil {
		return nil, fmt.Errorf("policy %q failed to resolve listeners: %w", p.PolicyName(), err)
	}

	receivers := make(map[string]any, len(listeners))
	for _, ap := range listeners {
		recID := component.MustNewIDWithName(ReceiverType, netlogsource.ReceiverName(ap))
		receivers[recID.String()] = map[string]any{
			"listen_address":     ap.String(),
			"one_log_per_packet": true,
			"add_attributes":     true,
			"resolve_names":      false,
			"operators":          udpNormalizeOperators(),
		}
	}

	return confmap.NewFromStringMap(map[string]any{
		"receivers": receivers,
	}), nil
}

// udpNormalizeOperators returns inline Stanza operators that normalize udplog
// receiver network attributes into the canonical socket-level OpenTelemetry
// semantic convention attributes with integer ports:
//   - network.transport ("udp")
//   - network.local.address (string)
//   - network.local.port (int)
//   - network.peer.address (string)
//   - network.peer.port (int)
//
// It handles both the default legacy net.* attributes and the alpha
// stanza.udp.useStableNetworkAttributes feature gate (which emits string
// server.port and client.port prior to open-telemetry/opentelemetry-collector-contrib#54200).
func udpNormalizeOperators() []any {
	return []any{
		map[string]any{
			"type":  "add",
			"id":    "set_network_transport",
			"field": "attributes['network.transport']",
			"value": "udp",
		},
		map[string]any{
			"type":  "remove",
			"id":    "remove_net_transport",
			"if":    `attributes != nil && attributes["net.transport"] != nil`,
			"field": "attributes['net.transport']",
		},
		map[string]any{
			"type": "move",
			"id":   "move_local_address",
			"if":   `attributes != nil && attributes["net.host.ip"] != nil`,
			"from": "attributes['net.host.ip']",
			"to":   "attributes['network.local.address']",
		},
		map[string]any{
			"type": "move",
			"id":   "move_peer_address",
			"if":   `attributes != nil && attributes["net.peer.ip"] != nil`,
			"from": "attributes['net.peer.ip']",
			"to":   "attributes['network.peer.address']",
		},
		map[string]any{
			"type":  "add",
			"id":    "parse_net_host_port",
			"if":    `attributes != nil && attributes["net.host.port"] != nil`,
			"field": "attributes['network.local.port']",
			"value": `EXPR(int(attributes["net.host.port"]))`,
		},
		map[string]any{
			"type":  "remove",
			"id":    "remove_net_host_port",
			"if":    `attributes != nil && attributes["net.host.port"] != nil`,
			"field": "attributes['net.host.port']",
		},
		map[string]any{
			"type":  "add",
			"id":    "parse_net_peer_port",
			"if":    `attributes != nil && attributes["net.peer.port"] != nil`,
			"field": "attributes['network.peer.port']",
			"value": `EXPR(int(attributes["net.peer.port"]))`,
		},
		map[string]any{
			"type":  "remove",
			"id":    "remove_net_peer_port",
			"if":    `attributes != nil && attributes["net.peer.port"] != nil`,
			"field": "attributes['net.peer.port']",
		},
		map[string]any{
			"type":  "add",
			"id":    "parse_server_port",
			"if":    `attributes != nil && attributes["server.port"] != nil`,
			"field": "attributes['network.local.port']",
			"value": `EXPR(int(attributes["server.port"]))`,
		},
		map[string]any{
			"type":  "remove",
			"id":    "remove_server_port",
			"if":    `attributes != nil && attributes["server.port"] != nil`,
			"field": "attributes['server.port']",
		},
		map[string]any{
			"type":  "add",
			"id":    "parse_client_port",
			"if":    `attributes != nil && attributes["client.port"] != nil`,
			"field": "attributes['network.peer.port']",
			"value": `EXPR(int(attributes["client.port"]))`,
		},
		map[string]any{
			"type":  "remove",
			"id":    "remove_client_port",
			"if":    `attributes != nil && attributes["client.port"] != nil`,
			"field": "attributes['client.port']",
		},
	}
}

// Merge consolidates multiple UdpLogSourcePolicy instances into a single Policy
// via order-independent canonical address deduplication and wildcard subsumption.
func Merge(policies ...*Policy) (*Policy, error) {
	if len(policies) == 0 {
		return nil, nil
	}
	if len(policies) == 1 {
		if policies[0] == nil {
			return nil, ErrNilProto
		}
		if err := policies[0].Validate(); err != nil {
			return nil, err
		}
		return policies[0], nil
	}

	var allAddrs []netip.AddrPort
	for _, pol := range policies {
		if pol == nil {
			return nil, ErrNilProto
		}
		if err := pol.Validate(); err != nil {
			return nil, err
		}
		listeners, err := pol.resolvedListeners()
		if err != nil {
			return nil, err
		}
		allAddrs = append(allAddrs, listeners...)
	}

	merged := netlogsource.ConsolidateAddresses(allAddrs)
	if len(merged) == 0 {
		return nil, ErrMissingListenAddress
	}

	return &Policy{
		id:        consolidatedPolicyID,
		listeners: merged,
	}, nil
}

// Consolidate implements googlepolicy.ConsolidatableSourcePolicy.
func (p *Policy) Consolidate(policies []googlepolicy.SourcePolicy) (googlepolicy.SourcePolicy, error) {
	if p == nil || (p.proto == nil && len(p.listeners) == 0) {
		return nil, ErrNilProto
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if len(policies) == 0 {
		return p, nil
	}

	hasSelf := false
	typedPolicies := make([]*Policy, 0, len(policies)+1)
	for _, sp := range policies {
		if sp == nil {
			return nil, ErrNilProto
		}
		if err := sp.Validate(); err != nil {
			return nil, fmt.Errorf("cannot consolidate invalid policy %q: %w", sp.PolicyName(), err)
		}
		pol, ok := sp.(*Policy)
		if !ok {
			return nil, fmt.Errorf("cannot consolidate policy of type %T with UdpLogSourcePolicy", sp)
		}
		if pol == p {
			hasSelf = true
		}
		typedPolicies = append(typedPolicies, pol)
	}
	if !hasSelf {
		typedPolicies = slices.Insert(typedPolicies, 0, p)
	}
	return Merge(typedPolicies...)
}
