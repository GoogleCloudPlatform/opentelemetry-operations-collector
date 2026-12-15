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

package googlecontrolplaneextension

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy"
)

// stubPolicy is a minimal googlepolicy.Policy implementation for exercising
// registrySource, which is the only part of this package that touches the
// process wide policy registry.
type stubPolicy struct {
	name       string
	policyType string
	class      googlepolicy.PolicyClass
}

func (s stubPolicy) PolicyName() string                    { return s.name }
func (s stubPolicy) PolicyType() string                    { return s.policyType }
func (s stubPolicy) PolicyClass() googlepolicy.PolicyClass { return s.class }
func (s stubPolicy) Validate() error                       { return nil }

type stubTransformationPolicy struct {
	stubPolicy
	signals []googlepolicy.Signal
}

func (s stubTransformationPolicy) TargetSignals() []googlepolicy.Signal { return s.signals }

func registerProcessor(t *testing.T, pipelineID string) {
	t.Helper()
	googlepolicy.RegisterProcessor(pipelineID)
	t.Cleanup(func() { googlepolicy.UnregisterProcessor(pipelineID) })
}

func setActivePolicySet(t *testing.T, ps *googlepolicy.PolicySet) {
	t.Helper()
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})
}

func TestRegistrySource_IsControlPlaneActive(t *testing.T) {
	assert.False(t, registrySource{}.IsControlPlaneActive())

	googlepolicy.RegisterProvider()
	t.Cleanup(googlepolicy.UnregisterProvider)
	assert.True(t, registrySource{}.IsControlPlaneActive())
}

func TestRegistrySource_NoActivePolicySet(t *testing.T) {
	assert.Equal(t, PolicySetState{}, registrySource{}.ActivePolicySet())
}

// An unnamed policy set with no policies (such as an empty local policy
// directory or an xDS response indicating the fleet has no assigned policy set)
// must read as inactive even though it carries a revision.
func TestRegistrySource_EmptyUnnamedPolicySetIsInactive(t *testing.T) {
	setActivePolicySet(t, &googlepolicy.PolicySet{
		RevisionID: "rev-empty",
		Policies:   map[string]*googlepolicy.PolicySetEntry{},
	})

	assert.Equal(t, PolicySetState{}, registrySource{}.ActivePolicySet())
}

// An xDS control-plane policy set revision with zero policies still carries an
// explicit PolicySetID and must report both its ID and revision so rollout
// convergence can distinguish it from an unconfigured collector.
func TestRegistrySource_EmptyControlPlanePolicySetIsActive(t *testing.T) {
	const psName = "projects/demo-project/locations/us-central1/policySets/empty-ps"

	setActivePolicySet(t, &googlepolicy.PolicySet{
		PolicySetID: psName,
		RevisionID:  "b2c3d479",
		Policies:    map[string]*googlepolicy.PolicySetEntry{},
	})

	assert.Equal(t, PolicySetState{ID: psName, Revision: "b2c3d479"}, registrySource{}.ActivePolicySet())
}

// The ID is taken from the registry snapshot as is, alongside the revision,
// so the two always describe the same policy set.
func TestRegistrySource_ReportsPolicySetIDAndRevision(t *testing.T) {
	const psName = "projects/demo-project/locations/us-central1/policySets/demo-ps"

	p := stubTransformationPolicy{
		stubPolicy: stubPolicy{name: psName + "/policies/log-filter-0", policyType: "filter", class: googlepolicy.PolicyClassTransformation},
		signals:    []googlepolicy.Signal{googlepolicy.SignalLogs},
	}
	registerProcessor(t, googlepolicy.CanonicalPipelineID(googlepolicy.SignalLogs))

	setActivePolicySet(t, &googlepolicy.PolicySet{
		PolicySetID: psName,
		RevisionID:  "rev-abc",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			p.name: {PolicyObj: p, Processed: true},
		},
	})

	assert.Equal(t, PolicySetState{ID: psName, Revision: "rev-abc"}, registrySource{}.ActivePolicySet())
}

// A file sourced policy set is active but carries no identity.
func TestRegistrySource_NoPolicySetID(t *testing.T) {
	local := stubPolicy{name: "default_gcp_destination", policyType: "gcp_destination", class: googlepolicy.PolicyClassDestination}

	setActivePolicySet(t, &googlepolicy.PolicySet{
		RevisionID: "rev-file-hash",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			local.name: {PolicyObj: local, Processed: true},
		},
	})

	assert.Equal(t, PolicySetState{Revision: "rev-file-hash"}, registrySource{}.ActivePolicySet())
}

func TestRegistrySource_RequiresCanonicalProcessorForTransformationSignals(t *testing.T) {
	const psName = "projects/demo-project/locations/us-central1/policySets/demo-ps"
	wantActive := PolicySetState{ID: psName, Revision: "b2c3d479"}

	logFilter := stubTransformationPolicy{
		stubPolicy: stubPolicy{name: psName + "/policies/log-filter", policyType: "log_filter", class: googlepolicy.PolicyClassTransformation},
		signals:    []googlepolicy.Signal{googlepolicy.SignalLogs},
	}
	metricFilter := stubTransformationPolicy{
		stubPolicy: stubPolicy{name: psName + "/policies/metric-filter", policyType: "metric_filter", class: googlepolicy.PolicyClassTransformation},
		signals:    []googlepolicy.Signal{googlepolicy.SignalMetrics},
	}
	traceFilter := stubTransformationPolicy{
		stubPolicy: stubPolicy{name: psName + "/policies/trace-filter", policyType: "trace_filter", class: googlepolicy.PolicyClassTransformation},
		signals:    []googlepolicy.Signal{googlepolicy.SignalTraces},
	}
	logSource := stubPolicy{name: psName + "/policies/filelog", policyType: "filelog_source", class: googlepolicy.PolicyClassSource}

	tests := []struct {
		name      string
		policies  []googlepolicy.Policy
		pipelines []string
		want      PolicySetState
	}{
		{
			name:     "log policy with no processors is inactive",
			policies: []googlepolicy.Policy{logFilter},
			want:     PolicySetState{},
		},
		{
			name:     "log policy with only metrics and traces canonical processors is inactive",
			policies: []googlepolicy.Policy{logFilter},
			pipelines: []string{
				googlepolicy.CanonicalPipelineID(googlepolicy.SignalMetrics),
				googlepolicy.CanonicalPipelineID(googlepolicy.SignalTraces),
			},
			want: PolicySetState{},
		},
		{
			name:      "log policy with only non-canonical logs processor is inactive",
			policies:  []googlepolicy.Policy{logFilter},
			pipelines: []string{"logs/custom"},
			want:      PolicySetState{},
		},
		{
			name:      "log policy with canonical logs processor is active",
			policies:  []googlepolicy.Policy{logFilter},
			pipelines: []string{googlepolicy.CanonicalPipelineID(googlepolicy.SignalLogs)},
			want:      wantActive,
		},
		{
			name:      "metric policy active when only canonical metrics processor runs",
			policies:  []googlepolicy.Policy{metricFilter},
			pipelines: []string{googlepolicy.CanonicalPipelineID(googlepolicy.SignalMetrics)},
			want:      wantActive,
		},
		{
			name:      "metric policy inactive when canonical metrics processor is absent",
			policies:  []googlepolicy.Policy{metricFilter},
			pipelines: []string{googlepolicy.CanonicalPipelineID(googlepolicy.SignalLogs)},
			want:      PolicySetState{},
		},
		{
			name:      "trace policy inactive when canonical traces processor is absent",
			policies:  []googlepolicy.Policy{traceFilter},
			pipelines: []string{googlepolicy.CanonicalPipelineID(googlepolicy.SignalLogs)},
			want:      PolicySetState{},
		},
		{
			name:      "trace policy active when canonical traces processor runs",
			policies:  []googlepolicy.Policy{traceFilter},
			pipelines: []string{googlepolicy.CanonicalPipelineID(googlepolicy.SignalTraces)},
			want:      wantActive,
		},
		{
			name:      "multi-signal policy set inactive when one targeted canonical pipeline is missing",
			policies:  []googlepolicy.Policy{logFilter, metricFilter},
			pipelines: []string{googlepolicy.CanonicalPipelineID(googlepolicy.SignalLogs)},
			want:      PolicySetState{},
		},
		{
			name:     "multi-signal policy set active when all targeted canonical pipelines run",
			policies: []googlepolicy.Policy{logFilter, metricFilter},
			pipelines: []string{
				googlepolicy.CanonicalPipelineID(googlepolicy.SignalLogs),
				googlepolicy.CanonicalPipelineID(googlepolicy.SignalMetrics),
			},
			want: wantActive,
		},
		{
			name:     "source-only policy set active without any processor",
			policies: []googlepolicy.Policy{logSource},
			want:     wantActive,
		},
		{
			name: "transformation policy without TransformationPolicy interface fails closed",
			policies: []googlepolicy.Policy{
				stubPolicy{name: psName + "/policies/opaque-transform", policyType: "opaque", class: googlepolicy.PolicyClassTransformation},
			},
			pipelines: []string{
				googlepolicy.CanonicalPipelineID(googlepolicy.SignalLogs),
				googlepolicy.CanonicalPipelineID(googlepolicy.SignalMetrics),
				googlepolicy.CanonicalPipelineID(googlepolicy.SignalTraces),
			},
			want: PolicySetState{},
		},
		{
			name: "transformation policy with empty TargetSignals fails closed",
			policies: []googlepolicy.Policy{
				stubTransformationPolicy{
					stubPolicy: stubPolicy{name: psName + "/policies/empty-signals", policyType: "empty", class: googlepolicy.PolicyClassTransformation},
				},
			},
			pipelines: []string{
				googlepolicy.CanonicalPipelineID(googlepolicy.SignalLogs),
				googlepolicy.CanonicalPipelineID(googlepolicy.SignalMetrics),
				googlepolicy.CanonicalPipelineID(googlepolicy.SignalTraces),
			},
			want: PolicySetState{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			entries := make(map[string]*googlepolicy.PolicySetEntry, len(tc.policies))
			for _, p := range tc.policies {
				entries[p.PolicyName()] = &googlepolicy.PolicySetEntry{PolicyObj: p}
			}
			setActivePolicySet(t, &googlepolicy.PolicySet{
				PolicySetID: psName,
				RevisionID:  "b2c3d479",
				Policies:    entries,
			})
			for _, pid := range tc.pipelines {
				registerProcessor(t, pid)
			}
			assert.Equal(t, tc.want, registrySource{}.ActivePolicySet())
		})
	}
}
