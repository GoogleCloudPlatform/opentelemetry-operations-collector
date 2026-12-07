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

// Package iissource compiles and evaluates IisSourcePolicy configurations.
// It translates IisSourcePolicy definitions into an OpenTelemetry Collector iis
// receiver and preprocessing pipeline that promotes iis.site and
// iis.application_pool onto metric datapoints before forwarding to the
// canonical workload metrics pipeline.
package iissource

import (
	"context"
	"errors"
	"fmt"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/confmap"
	"google.golang.org/protobuf/proto"
)

// PolicyType is the registered policy type identifier for IIS source policies.
const (
	PolicyType = "iis_source"

	// DefaultCollectionIntervalSeconds is used when collection_interval_seconds is unset.
	DefaultCollectionIntervalSeconds int32 = 60
	// MinCollectionIntervalSeconds is the minimum allowed scrape interval.
	MinCollectionIntervalSeconds int32 = 10
	// MaxCollectionIntervalSeconds is the maximum allowed scrape interval (24 hours).
	MaxCollectionIntervalSeconds int32 = 86400
)

const (
	// iisPipelineID is the dedicated preprocessing pipeline that normalizes IIS
	// resource attributes onto metric datapoints and compacts identical resources
	// before forwarding into metrics/googlecontrolplane.
	iisPipelineID = "metrics/iis_googlecontrolplane"
)

var (
	receiverID              = component.MustNewIDWithName("iis", "googlecontrolplane")
	transformProcessorID    = component.MustNewIDWithName("transform", "iis_googlecontrolplane")
	groupByAttrsProcessorID = component.MustNewIDWithName("groupbyattrs", "iis_googlecontrolplane")
	forwardConnectorID      = component.MustNewIDWithName("forward", "iis_googlecontrolplane")
)

var (
	// ErrNilProto is returned when a nil IisSourcePolicy protobuf is provided.
	ErrNilProto = errors.New("iis source policy proto cannot be nil")
	// ErrMissingID is returned when the policy ID is empty.
	ErrMissingID = errors.New("iis source policy id cannot be empty")
	// ErrInvalidCollectionInterval is returned when collection_interval_seconds is set to less than 10 or greater than 86400.
	ErrInvalidCollectionInterval = fmt.Errorf("collection_interval_seconds must be between %d and %d", MinCollectionIntervalSeconds, MaxCollectionIntervalSeconds)
)

// driver loads an IisSourcePolicy from either shape it can arrive in: the proto
// a control plane sends, or the map an authored config decodes to.
var driver = &googlepolicy.ProtoDriver[*policyv1.IisSourcePolicy]{
	Class: googlepolicy.PolicyClassSource,
	New: func(pb *policyv1.IisSourcePolicy) (googlepolicy.Policy, error) {
		return NewPolicyFromProto(pb)
	},
}

func init() {
	if err := googlepolicy.RegisterPolicyDriver(PolicyType, driver); err != nil {
		panic(err)
	}
}

// Policy represents a compiled, validated IisSourcePolicy ready for evaluation into Collector configuration.
type Policy struct {
	proto *policyv1.IisSourcePolicy
}

var (
	_ googlepolicy.Policy                     = (*Policy)(nil)
	_ googlepolicy.ComponentPolicy            = (*Policy)(nil)
	_ googlepolicy.SourcePolicy               = (*Policy)(nil)
	_ googlepolicy.ConsolidatableSourcePolicy = (*Policy)(nil)
)

// NewPolicyFromProto validates and compiles an IisSourcePolicy protobuf into a Policy.
// It defensively clones the input proto to prevent concurrent mutation by callers.
func NewPolicyFromProto(pb *policyv1.IisSourcePolicy) (*Policy, error) {
	if pb == nil {
		return nil, ErrNilProto
	}
	p := &Policy{proto: proto.Clone(pb).(*policyv1.IisSourcePolicy)}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return p, nil
}

// PolicyName returns the unique identifier of the policy.
func (p *Policy) PolicyName() string {
	if p == nil || p.proto == nil {
		return ""
	}
	return p.proto.GetId()
}

// PolicyType returns the policy type string ("iis_source").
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

// EffectiveCollectionIntervalSeconds returns the effective scrape interval in seconds.
// If collection_interval_seconds is unset, it defaults to DefaultCollectionIntervalSeconds (60).
func (p *Policy) EffectiveCollectionIntervalSeconds() int32 {
	if p == nil || p.proto == nil || p.proto.CollectionIntervalSeconds == nil {
		return DefaultCollectionIntervalSeconds
	}
	return *p.proto.CollectionIntervalSeconds
}

// Validate checks the fields of the policy.
// An IisSourcePolicy is valid if:
// 1. proto and ID are non-empty.
// 2. collection_interval_seconds, if set, is between MinCollectionIntervalSeconds (10) and MaxCollectionIntervalSeconds (86400).
func (p *Policy) Validate() error {
	if p == nil || p.proto == nil {
		return ErrNilProto
	}
	if p.proto.GetId() == "" {
		return ErrMissingID
	}
	if p.proto.CollectionIntervalSeconds != nil && (*p.proto.CollectionIntervalSeconds < MinCollectionIntervalSeconds || *p.proto.CollectionIntervalSeconds > MaxCollectionIntervalSeconds) {
		return ErrInvalidCollectionInterval
	}
	return nil
}

// Consolidate implements googlepolicy.ConsolidatableSourcePolicy.
// Multiple valid IisSourcePolicy instances merge into a single `iis` receiver using
// the minimum effective collection_interval_seconds across all policies.
func (p *Policy) Consolidate(policies []googlepolicy.SourcePolicy) (googlepolicy.SourcePolicy, error) {
	if p == nil || p.proto == nil {
		return nil, ErrNilProto
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if len(policies) == 0 {
		return p, nil
	}

	minInterval := p.EffectiveCollectionIntervalSeconds()

	for _, other := range policies {
		if other == nil {
			return nil, ErrNilProto
		}
		if err := other.Validate(); err != nil {
			return nil, fmt.Errorf("cannot consolidate invalid policy %q: %w", other.PolicyName(), err)
		}
		ip, ok := other.(*Policy)
		if !ok {
			return nil, fmt.Errorf("cannot consolidate policy of type %T into iis source policy", other)
		}
		interval := ip.EffectiveCollectionIntervalSeconds()
		if interval < minInterval {
			minInterval = interval
		}
	}

	cloned := proto.Clone(p.proto).(*policyv1.IisSourcePolicy)
	cloned.CollectionIntervalSeconds = proto.Int32(minInterval)
	return NewPolicyFromProto(cloned)
}

// pipelineConfig returns the map representation of the iis receiver,
// normalization processors, forward connector, and dedicated preprocessing
// pipeline. It is unexported and has no OS dependency so that configuration
// generation can be fully tested on all platforms.
//
// Upstream iisreceiver emits iis.site and iis.application_pool as resource
// attributes on separate ResourceMetrics per site and application pool (plus a
// resource-less ResourceMetrics for host-total counters). Cloud Monitoring OTLP
// ingestion (telemetry.googleapis.com) maps all of them onto the same
// prometheus_target Monitored Resource, drops non-target resource attributes
// from individual metric time series, and synthesizes one target_info/gauge
// point per ResourceMetrics. Without normalization, per-site and per-pool
// series collide with Duplicate TimeSeries rejections and target_info collides
// across ResourceMetrics in the same export request.
//
// The preprocessing pipeline copies iis.site and iis.application_pool onto
// datapoint attributes, strips them from resource attributes, compacts the now
// identical ResourceMetrics into a single ResourceMetrics via groupbyattrs, and
// forwards the result into metrics/googlecontrolplane.
func (p *Policy) pipelineConfig() map[string]any {
	return map[string]any{
		"receivers": map[string]any{
			receiverID.String(): map[string]any{
				"collection_interval": fmt.Sprintf("%ds", p.EffectiveCollectionIntervalSeconds()),
			},
		},
		"processors": map[string]any{
			transformProcessorID.String(): map[string]any{
				"error_mode": "ignore",
				"metric_statements": []any{
					map[string]any{
						"context": "datapoint",
						"statements": []any{
							// The `where ... != nil` guards are load-bearing: on ottl >= v0.162.0,
							// set() writes an empty value (ValueTypeEmpty) when the source resolves
							// to nil rather than skipping, which would stamp empty iis.site or
							// iis.application_pool attributes onto unrelated IIS metrics.
							`set(datapoint.attributes["iis.site"], resource.attributes["iis.site"]) where resource.attributes["iis.site"] != nil`,
							`set(datapoint.attributes["iis.application_pool"], resource.attributes["iis.application_pool"]) where resource.attributes["iis.application_pool"] != nil`,
						},
					},
					map[string]any{
						"context": "resource",
						"statements": []any{
							`delete_key(resource.attributes, "iis.site")`,
							`delete_key(resource.attributes, "iis.application_pool")`,
						},
					},
				},
			},
			groupByAttrsProcessorID.String(): map[string]any{},
		},
		"connectors": map[string]any{
			forwardConnectorID.String(): map[string]any{},
		},
		"service": map[string]any{
			"pipelines": map[string]any{
				iisPipelineID: map[string]any{
					"receivers": []any{receiverID.String()},
					"processors": []any{
						transformProcessorID.String(),
						groupByAttrsProcessorID.String(),
					},
					"exporters": []any{forwardConnectorID.String()},
				},
			},
		},
	}
}

// Evaluate produces the confmap for the iis receiver and its normalization
// pipeline. It configures collection_interval using the effective collection
// interval in seconds. On non-Windows platforms, it returns an empty
// configuration because Microsoft IIS is Windows-only.
func (p *Policy) Evaluate(_ context.Context) (*confmap.Conf, error) {
	if err := p.Validate(); err != nil {
		return nil, fmt.Errorf("policy %q failed validation: %w", p.PolicyName(), err)
	}

	if !isWindows {
		return confmap.New(), nil
	}

	return confmap.NewFromStringMap(p.pipelineConfig()), nil
}

// MetricReceiverIDs returns the forward connector ID feeding normalized IIS
// metrics into metrics/googlecontrolplane. On non-Windows platforms, it
// returns nil because Microsoft IIS is Windows-only.
func (p *Policy) MetricReceiverIDs() []component.ID {
	if !isWindows {
		return nil
	}
	return []component.ID{forwardConnectorID}
}

// LogReceiverIDs returns nil because IisSourcePolicy only handles the metrics signal.
func (p *Policy) LogReceiverIDs() []component.ID {
	return nil
}

// TraceReceiverIDs returns nil because IisSourcePolicy only handles the metrics signal.
func (p *Policy) TraceReceiverIDs() []component.ID {
	return nil
}
