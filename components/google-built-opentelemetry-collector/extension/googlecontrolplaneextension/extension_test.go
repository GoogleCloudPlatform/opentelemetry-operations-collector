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
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/extension/extensiontest"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/components/google-built-opentelemetry-collector/extension/googlecontrolplaneextension/internal/metadata"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/components/google-built-opentelemetry-collector/extension/googlecontrolplaneextension/internal/telemetry"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy"
)

// fakeSource is a PolicyStateSource test double. Because the extension depends
// on the narrow interface rather than on pkg/googlepolicy, these tests never
// touch the process wide policy registry.
type fakeSource struct {
	revisionID  string
	policySetID string
	inactive    bool
}

func (f fakeSource) ActivePolicySet() PolicySetState {
	return PolicySetState{ID: f.policySetID, Revision: f.revisionID}
}

func (f fakeSource) IsControlPlaneActive() bool { return !f.inactive }

// fakeBinder is an xdsMetricsBinder test double that records every
// MeterProvider it is given, so these tests never set the process wide xDS
// MeterProvider in pkg/googlepolicy.
type fakeBinder struct {
	bound []metric.MeterProvider
}

func (f *fakeBinder) BindXDSMeterProvider(mp metric.MeterProvider) {
	f.bound = append(f.bound, mp)
}

// newTestExtension wires the extension up to a real SDK MeterProvider backed by
// a manual reader, so tests can assert on the actual emitted metrics.
//
// There is no Config parameter because the extension has nothing to configure:
// everything it reports comes from the source.
func newTestExtension(t *testing.T, source PolicyStateSource) (*controlPlaneExtension, *sdkmetric.ManualReader) {
	t.Helper()

	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))

	set := extensiontest.NewNopSettings(metadata.Type)
	set.TelemetrySettings.MeterProvider = mp

	return newControlPlaneExtension(&Config{}, set, source, &fakeBinder{}), reader
}

func collect(t *testing.T, reader *sdkmetric.ManualReader) map[string][]metricdata.DataPoint[int64] {
	t.Helper()

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))

	out := map[string][]metricdata.DataPoint[int64]{}
	for _, sm := range rm.ScopeMetrics {
		assert.Equal(t, metadata.ScopeName, sm.Scope.Name)
		assert.Equal(t, telemetry.SchemaURL, sm.Scope.SchemaURL)
		for _, m := range sm.Metrics {
			g, ok := m.Data.(metricdata.Gauge[int64])
			if !ok {
				continue
			}
			out[m.Name] = g.DataPoints
		}
	}
	return out
}

func attrsOf(dp metricdata.DataPoint[int64]) map[string]string {
	out := map[string]string{}
	for _, kv := range dp.Attributes.ToSlice() {
		out[string(kv.Key)] = kv.Value.String()
	}
	return out
}

// The metric contract, spelled out literally rather than taken from the
// generated code, so that a rename in the schema fails these tests.
const (
	metricPolicySetActive = "gcp.policy.set.active"
	attrPolicySetID       = "gcp.policy.set.id"
)

const testPolicySetID = "projects/my-project/locations/us-central1/policySets/demo-ps"

func TestExtension_ReportsActivePolicySet(t *testing.T) {
	ext, reader := newTestExtension(t, fakeSource{
		revisionID:  "b2c3d479",
		policySetID: testPolicySetID,
	})

	require.NoError(t, ext.Start(context.Background(), componenttest.NewNopHost()))
	t.Cleanup(func() { assert.NoError(t, ext.Shutdown(context.Background())) })

	metrics := collect(t, reader)

	// One metric, one series. This extension reports set level state only;
	// per-policy application is reported as an OTLP event elsewhere.
	require.Len(t, metrics, 1)

	setActive := metrics[metricPolicySetActive]
	require.Len(t, setActive, 1)
	assert.Equal(t, int64(0xb2c3d479), setActive[0].Value)
	assert.Equal(t, map[string]string{
		attrPolicySetID: testPolicySetID,
	}, attrsOf(setActive[0]))
}

// When the extension is configured independently without the control plane
// provider, gcp.policy.set.active must not be emitted.
func TestExtension_DoesNotEmitWhenControlPlaneInactive(t *testing.T) {
	ext, reader := newTestExtension(t, fakeSource{inactive: true})

	require.NoError(t, ext.Start(context.Background(), componenttest.NewNopHost()))
	t.Cleanup(func() { assert.NoError(t, ext.Shutdown(context.Background())) })

	metrics := collect(t, reader)
	assert.Empty(t, metrics[metricPolicySetActive])
}

// A collector with no active policy set must still emit a gcp.policy.set.active
// series with value -1, otherwise joins against other collector metrics silently drop rows.
func TestExtension_ReportsNegativeOneWhenNoActivePolicySet(t *testing.T) {
	ext, reader := newTestExtension(t, fakeSource{})

	require.NoError(t, ext.Start(context.Background(), componenttest.NewNopHost()))
	t.Cleanup(func() { assert.NoError(t, ext.Shutdown(context.Background())) })

	metrics := collect(t, reader)

	setActive := metrics[metricPolicySetActive]
	require.Len(t, setActive, 1)
	assert.Equal(t, int64(-1), setActive[0].Value)
	// With no active policy set, there is no policy set identity to report. The
	// label is present but empty rather than absent, so the series shape matches
	// that of an active collector.
	assert.Equal(t, map[string]string{
		attrPolicySetID: "",
	}, attrsOf(setActive[0]))
}

// End-to-end check with registrySource: an xDS PolicySet revision with zero
// policies still carries a PolicySetID and must emit its parsed revision ID and
// gcp.policy.set.id rather than -1.
func TestExtension_RegistrySource_EmptyControlPlanePolicySetReportsActiveRevision(t *testing.T) {
	googlepolicy.RegisterProvider()
	t.Cleanup(googlepolicy.UnregisterProvider)

	setActivePolicySet(t, &googlepolicy.PolicySet{
		PolicySetID: testPolicySetID,
		RevisionID:  "b2c3d479",
		Policies:    map[string]*googlepolicy.PolicySetEntry{},
	})

	ext, reader := newTestExtension(t, registrySource{})
	require.NoError(t, ext.Start(context.Background(), componenttest.NewNopHost()))
	t.Cleanup(func() { assert.NoError(t, ext.Shutdown(context.Background())) })

	setActive := collect(t, reader)[metricPolicySetActive]
	require.Len(t, setActive, 1)
	assert.Equal(t, int64(0xb2c3d479), setActive[0].Value)
	assert.Equal(t, map[string]string{
		attrPolicySetID: testPolicySetID,
	}, attrsOf(setActive[0]))
}

// End-to-end check with registrySource: an empty file-sourced PolicySet
// (PolicySetID == "", len(Policies) == 0) must still emit -1 with empty
// gcp.policy.set.id even though it carries a directory SHA-256 revision hash.
func TestExtension_RegistrySource_EmptyFilePolicySetReportsNegativeOne(t *testing.T) {
	googlepolicy.RegisterProvider()
	t.Cleanup(googlepolicy.UnregisterProvider)

	setActivePolicySet(t, &googlepolicy.PolicySet{
		RevisionID: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		Policies:   map[string]*googlepolicy.PolicySetEntry{},
	})

	ext, reader := newTestExtension(t, registrySource{})
	require.NoError(t, ext.Start(context.Background(), componenttest.NewNopHost()))
	t.Cleanup(func() { assert.NoError(t, ext.Shutdown(context.Background())) })

	setActive := collect(t, reader)[metricPolicySetActive]
	require.Len(t, setActive, 1)
	assert.Equal(t, int64(-1), setActive[0].Value)
	assert.Equal(t, map[string]string{
		attrPolicySetID: "",
	}, attrsOf(setActive[0]))
}

// End-to-end check with registrySource: a policy set containing a log
// transformation policy emits -1 with an empty gcp.policy.set.id when
// googlepolicy is not running in logs/googlecontrolplane (even if it runs in
// metrics/googlecontrolplane), and flips to the revision once started.
func TestExtension_RegistrySource_TracksCanonicalProcessorEnforcement(t *testing.T) {
	googlepolicy.RegisterProvider()
	t.Cleanup(googlepolicy.UnregisterProvider)
	registerProcessor(t, googlepolicy.CanonicalPipelineID(googlepolicy.SignalMetrics))

	setActivePolicySet(t, &googlepolicy.PolicySet{
		PolicySetID: testPolicySetID,
		RevisionID:  "b2c3d479",
		Policies:    map[string]*googlepolicy.PolicySetEntry{},
	})

	ext, reader := newTestExtension(t, registrySource{})
	require.NoError(t, ext.Start(context.Background(), componenttest.NewNopHost()))
	t.Cleanup(func() { assert.NoError(t, ext.Shutdown(context.Background())) })

	// Empty policy set has no transformation policies and reports active.
	setActive := collect(t, reader)[metricPolicySetActive]
	require.Len(t, setActive, 1)
	assert.Equal(t, int64(0xb2c3d479), setActive[0].Value)
	assert.Equal(t, map[string]string{attrPolicySetID: testPolicySetID}, attrsOf(setActive[0]))

	// Adding a log transformation policy while logs/googlecontrolplane lacks googlepolicy reports -1.
	logFilter := stubTransformationPolicy{
		stubPolicy: stubPolicy{name: testPolicySetID + "/policies/log-filter", policyType: "log_filter", class: googlepolicy.PolicyClassTransformation},
		signals:    []googlepolicy.Signal{googlepolicy.SignalLogs},
	}
	googlepolicy.SetActivePolicySet(&googlepolicy.PolicySet{
		PolicySetID: testPolicySetID,
		RevisionID:  "c3d4e580",
		Policies:    map[string]*googlepolicy.PolicySetEntry{logFilter.name: {PolicyObj: logFilter}},
	})

	setActive = collect(t, reader)[metricPolicySetActive]
	require.Len(t, setActive, 1)
	assert.Equal(t, int64(-1), setActive[0].Value)
	assert.Equal(t, map[string]string{attrPolicySetID: ""}, attrsOf(setActive[0]))

	// Starting googlepolicy on logs/googlecontrolplane restores the active revision.
	logsPipe := googlepolicy.CanonicalPipelineID(googlepolicy.SignalLogs)
	googlepolicy.RegisterProcessor(logsPipe)
	t.Cleanup(func() { googlepolicy.UnregisterProcessor(logsPipe) })

	setActive = collect(t, reader)[metricPolicySetActive]
	require.Len(t, setActive, 1)
	assert.Equal(t, int64(0xc3d4e580), setActive[0].Value)
	assert.Equal(t, map[string]string{attrPolicySetID: testPolicySetID}, attrsOf(setActive[0]))
}

// The callback is a pull, so a policy set applied after Start is picked up on
// the next collection without any watcher plumbing.
func TestExtension_PicksUpPolicySetChanges(t *testing.T) {
	source := &mutableSource{}
	ext, reader := newTestExtension(t, source)

	require.NoError(t, ext.Start(context.Background(), componenttest.NewNopHost()))
	t.Cleanup(func() { assert.NoError(t, ext.Shutdown(context.Background())) })

	assert.Equal(t, int64(-1), collect(t, reader)[metricPolicySetActive][0].Value)

	source.set("b2c3d479", testPolicySetID)

	metrics := collect(t, reader)
	setActive := metrics[metricPolicySetActive]
	require.Len(t, setActive, 1)
	assert.Equal(t, int64(0xb2c3d479), setActive[0].Value)
	attrs := attrsOf(setActive[0])
	// Identity is read on every collection, so it tracks the policy set rather
	// than being captured once at Start.
	assert.Equal(t, testPolicySetID, attrs[attrPolicySetID])
}

func TestExtension_UnparseableRevisionReportsNegativeOne(t *testing.T) {
	ext, reader := newTestExtension(t, fakeSource{
		revisionID:  "unparseable-rev",
		policySetID: testPolicySetID,
	})

	require.NoError(t, ext.Start(context.Background(), componenttest.NewNopHost()))
	t.Cleanup(func() { assert.NoError(t, ext.Shutdown(context.Background())) })

	metrics := collect(t, reader)
	setActive := metrics[metricPolicySetActive]
	require.Len(t, setActive, 1)
	assert.Equal(t, int64(-1), setActive[0].Value)
	assert.Equal(t, map[string]string{
		attrPolicySetID: testPolicySetID,
	}, attrsOf(setActive[0]))
}

func TestExtension_SHA256RevisionReportsFirst8HexChars(t *testing.T) {
	ext, reader := newTestExtension(t, fakeSource{
		revisionID:  "b2c3d4790123456789abcdef0123456789abcdef0123456789abcdef01234567",
		policySetID: testPolicySetID,
	})

	require.NoError(t, ext.Start(context.Background(), componenttest.NewNopHost()))
	t.Cleanup(func() { assert.NoError(t, ext.Shutdown(context.Background())) })

	metrics := collect(t, reader)
	setActive := metrics[metricPolicySetActive]
	require.Len(t, setActive, 1)
	assert.Equal(t, int64(0xb2c3d479), setActive[0].Value)
	assert.Equal(t, map[string]string{
		attrPolicySetID: testPolicySetID,
	}, attrsOf(setActive[0]))
}

func TestExtension_DecimalRevision(t *testing.T) {
	ext, reader := newTestExtension(t, fakeSource{
		revisionID:  "42",
		policySetID: testPolicySetID,
	})

	require.NoError(t, ext.Start(context.Background(), componenttest.NewNopHost()))
	t.Cleanup(func() { assert.NoError(t, ext.Shutdown(context.Background())) })

	metrics := collect(t, reader)
	setActive := metrics[metricPolicySetActive]
	require.Len(t, setActive, 1)
	assert.Equal(t, int64(42), setActive[0].Value)
	assert.Equal(t, map[string]string{
		attrPolicySetID: testPolicySetID,
	}, attrsOf(setActive[0]))
}

func TestParseRevisionValue(t *testing.T) {
	tests := []struct {
		name    string
		rev     string
		wantVal int64
		wantOk  bool
	}{
		{name: "empty", rev: "", wantVal: -1, wantOk: true},
		{name: "8-hex lowercase", rev: "b2c3d479", wantVal: 0xb2c3d479, wantOk: true},
		{name: "8-hex uppercase", rev: "B2C3D479", wantVal: 0xb2c3d479, wantOk: true},
		{name: "8-hex leading zeros", rev: "0000002a", wantVal: 42, wantOk: true},
		{name: "64-hex sha256", rev: "b2c3d4790123456789abcdef0123456789abcdef0123456789abcdef01234567", wantVal: 0xb2c3d479, wantOk: true},
		{name: "decimal", rev: "100", wantVal: 100, wantOk: true},
		{name: "invalid non-hex", rev: "invalid!", wantVal: 0, wantOk: false},
		{name: "invalid 8-char non-hex", rev: "zzzzzzzz", wantVal: 0, wantOk: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			val, ok := parseRevisionValue(tt.rev)
			assert.Equal(t, tt.wantVal, val)
			assert.Equal(t, tt.wantOk, ok)
		})
	}
}

// Shutdown must unregister the callback so the instruments stop being observed.
func TestExtension_ShutdownUnregistersCallback(t *testing.T) {
	ext, reader := newTestExtension(t, fakeSource{revisionID: "rev-789"})

	require.NoError(t, ext.Start(context.Background(), componenttest.NewNopHost()))
	require.Len(t, collect(t, reader)[metricPolicySetActive], 1)

	require.NoError(t, ext.Shutdown(context.Background()))
	assert.Empty(t, collect(t, reader)[metricPolicySetActive])

	// Shutdown is idempotent.
	assert.NoError(t, ext.Shutdown(context.Background()))
}

// A nil MeterProvider must not be fatal; the extension simply reports nothing,
// and has no MeterProvider to hand to the xDS client.
func TestExtension_NilMeterProviderIsNotFatal(t *testing.T) {
	set := extensiontest.NewNopSettings(metadata.Type)
	set.TelemetrySettings.MeterProvider = nil

	binder := &fakeBinder{}
	ext := newControlPlaneExtension(&Config{}, set, fakeSource{}, binder)
	require.NoError(t, ext.Start(context.Background(), componenttest.NewNopHost()))
	assert.NoError(t, ext.Shutdown(context.Background()))
	assert.Empty(t, binder.bound)
}

// Start must hand the collector's MeterProvider to the xDS client, and
// Shutdown must take it back, once.
func TestExtension_BindsXDSMeterProviderForItsLifetime(t *testing.T) {
	mp := sdkmetric.NewMeterProvider()
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })

	set := extensiontest.NewNopSettings(metadata.Type)
	set.TelemetrySettings.MeterProvider = mp

	binder := &fakeBinder{}
	ext := newControlPlaneExtension(&Config{}, set, fakeSource{}, binder)

	require.NoError(t, ext.Start(context.Background(), componenttest.NewNopHost()))
	require.Len(t, binder.bound, 1)
	assert.Same(t, mp, binder.bound[0], "Start must bind the collector's MeterProvider")

	require.NoError(t, ext.Shutdown(context.Background()))
	require.Len(t, binder.bound, 2)
	assert.Nil(t, binder.bound[1], "Shutdown must unbind")

	// A second Shutdown must not unbind a MeterProvider that a newer
	// extension instance may have bound since.
	require.NoError(t, ext.Shutdown(context.Background()))
	assert.Len(t, binder.bound, 2)
}

// An extension that was never started bound nothing, so its Shutdown must not
// unbind a MeterProvider that another instance bound.
func TestExtension_ShutdownWithoutStartDoesNotUnbind(t *testing.T) {
	binder := &fakeBinder{}
	ext := newControlPlaneExtension(&Config{}, extensiontest.NewNopSettings(metadata.Type), fakeSource{}, binder)

	require.NoError(t, ext.Shutdown(context.Background()))
	assert.Empty(t, binder.bound)
}

// When identity cannot be derived, for example a collector running file sourced
// policies whose names are not resource names, gcp.policy.set.id must still
// appear as a label, just empty. Omitting the key entirely would give the
// series a different attribute set than a control plane managed collector, so
// a query written against one would not match the other.
func TestExtension_UnderivablePolicySetIDIsEmptyNotAbsent(t *testing.T) {
	ext, reader := newTestExtension(t, fakeSource{revisionID: "b2c3d479"})

	require.NoError(t, ext.Start(context.Background(), componenttest.NewNopHost()))
	t.Cleanup(func() { assert.NoError(t, ext.Shutdown(context.Background())) })

	setActive := collect(t, reader)[metricPolicySetActive]
	require.Len(t, setActive, 1)
	assert.Equal(t, int64(0xb2c3d479), setActive[0].Value)

	attrs := attrsOf(setActive[0])
	require.Contains(t, attrs, attrPolicySetID)
	assert.Empty(t, attrs[attrPolicySetID])
}

// Guards against accidental renames. These names are the contract downstream
// dashboards and alerting policies are written against, and a rename is a
// silent breakage rather than a compile error on their side.
//
// The dots survive into Cloud Monitoring in both the metric name and the label
// keys, so these are queried with PromQL's UTF-8 quoted syntax rather than an
// underscored alias.
//
// The attribute keys are checked by the tests above, which read the emitted
// data points by these literal keys.
func TestMetricContractIsStable(t *testing.T) {
	assert.Equal(t, metricPolicySetActive, telemetry.PolicySetActiveMetricName)
}

type mutableSource struct {
	state PolicySetState
}

func (m *mutableSource) ActivePolicySet() PolicySetState { return m.state }
func (m *mutableSource) IsControlPlaneActive() bool      { return true }
func (m *mutableSource) set(rev, policySetID string) {
	m.state = PolicySetState{ID: policySetID, Revision: rev}
}
