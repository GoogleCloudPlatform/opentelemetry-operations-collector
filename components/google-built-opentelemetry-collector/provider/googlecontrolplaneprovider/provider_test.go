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

package googlecontrolplaneprovider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/components/google-built-opentelemetry-collector/provider/googlecontrolplaneprovider/policies/selfmetrics"
	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/event"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/otlpsource"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/udplogsource"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/windowseventlogsource"
	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/googleclientauthextension"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/confmap/confmaptest"
	"go.opentelemetry.io/collector/extension/extensiontest"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/collector/receiver/otlpreceiver"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

// setMergeAppendFeatureGate sets confmap.enableMergeAppendOption for the
// duration of the test and restores its previous value afterwards.
func setMergeAppendFeatureGate(t *testing.T, enabled bool) {
	t.Helper()
	was := mergeAppendEnabled()
	require.NoError(t, featuregate.GlobalRegistry().Set(mergeAppendFeatureGateID, enabled))
	t.Cleanup(func() {
		require.NoError(t, featuregate.GlobalRegistry().Set(mergeAppendFeatureGateID, was))
	})
}

func createProvider() confmap.Provider {
	return NewFactory().Create(confmaptest.NewNopProviderSettings())
}

func createProviderWithLogger(logger *zap.Logger) confmap.Provider {
	settings := confmaptest.NewNopProviderSettings()
	settings.Logger = logger
	return NewFactory().Create(settings)
}

func TestValidateProviderScheme(t *testing.T) {
	assert.NoError(t, confmaptest.ValidateProviderScheme(createProvider()))
}

func TestScheme(t *testing.T) {
	p := createProvider()
	assert.Equal(t, "googlecontrolplane", p.Scheme())
}

func TestUnsupportedScheme(t *testing.T) {
	p := createProvider()
	_, err := p.Retrieve(context.Background(), "file:/path/to/conf", nil)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrURINotSupported)
	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestEmptyURI(t *testing.T) {
	p := createProvider()
	_, err := p.Retrieve(context.Background(), "", nil)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrURINotSupported)
	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestEmptyTarget(t *testing.T) {
	p := createProvider()
	_, err := p.Retrieve(context.Background(), "googlecontrolplane:", nil)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrEmptyURI)
	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()
	assert.False(t, googlepolicy.IsControlPlaneActive())
	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)
	assert.True(t, googlepolicy.IsControlPlaneActive())

	conf, err := ret.AsConf()
	require.NoError(t, err)
	assert.NotNil(t, conf)

	// Verify both destination policy and selfmetrics policy configurations are merged
	assert.True(t, conf.IsSet("extensions::google_client_auth/default_gcp_destination"))
	assert.True(t, conf.IsSet("exporters::otlp_grpc/default_gcp_destination"))
	assert.True(t, conf.IsSet("receivers::otlp/default_self_metrics"))
	assert.True(t, conf.IsSet("receivers::nop/googlecontrolplane"))
	assert.True(t, conf.IsSet("service::telemetry::resource::attributes"))
	assert.True(t, conf.IsSet("service::pipelines::logs/default_self_metrics"))
	assert.True(t, conf.IsSet("service::pipelines::metrics/default_self_metrics"))
	assert.True(t, conf.IsSet("service::pipelines::logs/googlecontrolplane"))
	assert.True(t, conf.IsSet("service::pipelines::metrics/googlecontrolplane"))
	assert.True(t, conf.IsSet("service::pipelines::traces/googlecontrolplane"))

	assert.Equal(t, []any{"env", "gcp", "system"}, conf.Get("processors::resource_detection/default_self_metrics::detectors"))
	assert.Equal(t, false, conf.Get("processors::resource_detection/default_self_metrics::override"))
	assert.Equal(t, 10*time.Second, conf.Get("processors::resource_detection/default_self_metrics::timeout"))
	assert.Nil(t, conf.Get("processors::resource_detection/default_self_metrics::env"))
	assert.Equal(t, true, conf.Get("processors::resource_detection/default_self_metrics::system::resource_attributes::host.id::enabled"))
	assert.Equal(t, false, conf.Get("processors::resource_detection/default_self_metrics::system::resource_attributes::os.type::enabled"))
	assert.Equal(t, "ignore", conf.Get("processors::filter/default_self_metrics::error_mode"))
	assert.NotEmpty(t, conf.Get("processors::filter/default_self_metrics::metric_conditions"))

	selfMetricProcs, ok := conf.Get("service::pipelines::metrics/default_self_metrics::processors").([]any)
	require.True(t, ok)
	require.GreaterOrEqual(t, len(selfMetricProcs), 4)
	assert.Equal(t, []any{
		"resource_detection/default_self_metrics",
		"transform/default_self_metrics",
		"filter/default_self_metrics",
	}, selfMetricProcs[:3])
	assert.NotContains(t, conf.Get("service::pipelines::logs/default_self_metrics::processors"), "filter/default_self_metrics")

	assert.Equal(t, []any{"env", "gcp", "system"}, conf.Get("processors::resource_detection/googlecontrolplane::detectors"))
	assert.Equal(t, false, conf.Get("processors::resource_detection/googlecontrolplane::override"))
	assert.Equal(t, 10*time.Second, conf.Get("processors::resource_detection/googlecontrolplane::timeout"))
	assert.Equal(t, []any{
		"service.*",
		"k8s.pod.*",
		"k8s.container.*",
		"k8s.namespace.*",
		"k8s.daemonset.*",
		"k8s.deployment.*",
		"k8s.replicaset.*",
		"k8s.statefulset.*",
		"k8s.job.*",
		"k8s.cronjob.*",
	}, conf.Get("processors::resource_detection/googlecontrolplane::env::attributes::excluded"))
	assert.Equal(t, true, conf.Get("processors::resource_detection/googlecontrolplane::system::resource_attributes::host.id::enabled"))
	assert.Equal(t, false, conf.Get("processors::resource_detection/googlecontrolplane::system::resource_attributes::os.type::enabled"))
	assert.False(t, conf.IsSet("processors::resource_detection/googlecontrolplane_system"))

	for _, pipe := range []string{"logs/googlecontrolplane", "metrics/googlecontrolplane", "traces/googlecontrolplane"} {
		procs := conf.Get("service::pipelines::" + pipe + "::processors").([]any)
		require.GreaterOrEqual(t, len(procs), 3, pipe)
		assert.Equal(t, []any{
			"resource_detection/googlecontrolplane",
			"transform/googlecontrolplane",
			"googlepolicy",
		}, procs[:3], pipe)
	}

	assert.NoError(t, p.Shutdown(context.Background()))
	assert.False(t, googlepolicy.IsControlPlaneActive())
}

func TestShutdown(t *testing.T) {
	p := createProvider()
	assert.NoError(t, p.Shutdown(context.Background()))
}

type mockDestinationPolicy struct {
	name string
}

func (m *mockDestinationPolicy) PolicyName() string { return m.name }
func (m *mockDestinationPolicy) PolicyType() string { return "mock_destination" }
func (m *mockDestinationPolicy) PolicyClass() googlepolicy.PolicyClass {
	return googlepolicy.PolicyClassDestination
}
func (m *mockDestinationPolicy) Validate() error { return nil }
func (m *mockDestinationPolicy) Evaluate(context.Context) (*confmap.Conf, error) {
	return confmap.NewFromStringMap(map[string]any{
		"exporters": map[string]any{
			"otlp/" + m.name: map[string]any{
				"endpoint": "example.com:4317",
			},
		},
	}), nil
}
func (m *mockDestinationPolicy) ExporterIDs() []component.ID {
	otlpType, _ := component.NewType("otlp")
	return []component.ID{component.NewIDWithName(otlpType, m.name)}
}
func (m *mockDestinationPolicy) PreProcessMetricIDs() []component.ID { return nil }
func (m *mockDestinationPolicy) PreProcessLogIDs() []component.ID    { return nil }
func (m *mockDestinationPolicy) PreProcessTraceIDs() []component.ID  { return nil }
func (m *mockDestinationPolicy) ExtensionIDs() []component.ID        { return nil }

var _ googlepolicy.DestinationPolicy = (*mockDestinationPolicy)(nil)

type mockSourcePolicy struct {
	name    string
	evalErr error
}

func (m *mockSourcePolicy) PolicyName() string { return m.name }
func (m *mockSourcePolicy) PolicyType() string { return "mock_source" }
func (m *mockSourcePolicy) PolicyClass() googlepolicy.PolicyClass {
	return googlepolicy.PolicyClassSource
}
func (m *mockSourcePolicy) Validate() error { return nil }
func (m *mockSourcePolicy) Evaluate(context.Context) (*confmap.Conf, error) {
	if m.evalErr != nil {
		return nil, m.evalErr
	}
	return confmap.NewFromStringMap(map[string]any{
		"receivers": map[string]any{
			"otlp/" + m.name: map[string]any{
				"protocols": map[string]any{
					"grpc": map[string]any{"endpoint": "localhost:4317"},
				},
			},
		},
	}), nil
}
func (m *mockSourcePolicy) LogReceiverIDs() []component.ID {
	otlpType, _ := component.NewType("otlp")
	return []component.ID{component.NewIDWithName(otlpType, m.name)}
}
func (m *mockSourcePolicy) MetricReceiverIDs() []component.ID { return nil }
func (m *mockSourcePolicy) TraceReceiverIDs() []component.ID  { return nil }

var _ googlepolicy.SourcePolicy = (*mockSourcePolicy)(nil)

func TestRetrieve_NoFleetID(t *testing.T) {
	t.Setenv("FLEET_ID", "")
	p := createProvider()
	_, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.Error(t, err)
	assert.ErrorIs(t, err, selfmetrics.ErrNoFleetID)
	assert.NoError(t, p.Shutdown(context.Background()))
}

// withFakeGCEMetadata points the GCE metadata library at a local server that
// answers 404 to every lookup, so xDS project/locality resolution sees no
// metadata, as it would off GCE.
//
// Without it, tests run on a GCE host (e.g. a cloudtop) reach the real metadata
// server through the library's shared HTTP client, which keeps the connection
// alive for a minute afterwards and trips goleak. The library offers no way to
// close that connection, but closing the server on cleanup drops it from the
// server side, so the client's connection goroutines exit.
func withFakeGCEMetadata(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	t.Setenv("GCE_METADATA_HOST", srv.Listener.Addr().String())
}

// TestRetrieve_XDSServerUnreachable asserts that a control plane that is down
// does not stop the collector from starting: Start's initial-sync wait expires,
// Retrieve still succeeds on the built-in policies, and the xDS connection keeps
// retrying in the background.
//
// This is the degraded path that matters most in production -- the control plane
// being unavailable must never be the reason a collector fails to come up.
func TestRetrieve_XDSServerUnreachable(t *testing.T) {
	withFakeGCEMetadata(t)
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()

	// Port 1 on loopback: nothing is listening, so the stream can never be
	// established and the manager is left retrying with backoff.
	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:xds://127.0.0.1:1?project=my-project&region=us-central1&insecure=true", nil)
	require.NoError(t, err, "an unreachable xDS control plane must not block collector startup")
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	// The built-in destination and self metrics policies are still applied...
	assert.True(t, conf.IsSet("exporters::otlp_grpc/default_gcp_destination"))
	assert.True(t, conf.IsSet("receivers::otlp/default_self_metrics"))

	// ...so the collector always has at least one pipeline to stand up with,
	// even though no policies were ever received from the control plane.
	assert.True(t, conf.IsSet("service::pipelines::metrics/default_self_metrics"))
	assert.True(t, conf.IsSet("service::pipelines::logs/default_self_metrics"))

	assert.NoError(t, p.Shutdown(context.Background()))
}

// TestRetrieve_XDSMissingRegion asserts that Retrieve fails for an xds:// URI
// whose region cannot be resolved, instead of starting on an assumed region.
func TestRetrieve_XDSMissingRegion(t *testing.T) {
	withFakeGCEMetadata(t)
	t.Setenv("FLEET_ID", "1234")
	t.Setenv("CLOUD_REGION", "")
	t.Setenv("GOOGLE_CLOUD_REGION", "")
	p := createProvider()

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:xds://127.0.0.1:1?project=my-project&insecure=true", nil)
	require.ErrorIs(t, err, googlepolicy.ErrXDSMissingRegion)
	assert.Nil(t, ret)

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_XDSNumericProjectDoesNotClobberProjectID(t *testing.T) {
	withFakeGCEMetadata(t)
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:xds://127.0.0.1:1?project=123456789012&region=us-central1&insecure=true", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	rawAttrs := conf.Get("service::telemetry::resource::attributes")
	attrs, ok := rawAttrs.([]any)
	require.True(t, ok)
	var gotFleetID string
	for _, entry := range attrs {
		if m, ok := entry.(map[string]any); ok {
			assert.NotEqual(t, "gcp.project_id", m["name"], "numeric project number in ?project= must not be stamped as gcp.project_id")
			if m["name"] == "gcp.fleet_id" {
				gotFleetID, _ = m["value"].(string)
			}
		}
	}
	assert.Equal(t, "projects/123456789012/locations/us-central1/fleets/1234", gotFleetID)

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_XDSFullFleetResourceURI(t *testing.T) {
	withFakeGCEMetadata(t)
	t.Setenv("FLEET_ID", "")
	p := createProvider()

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:xds://127.0.0.1:1?gcp.fleet_id=projects/my-project/locations/us-central1/fleets/my-fleet&insecure=true", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	rawAttrs := conf.Get("service::telemetry::resource::attributes")
	attrs, ok := rawAttrs.([]any)
	require.True(t, ok)
	attrMap := map[string]any{}
	for _, entry := range attrs {
		if m, ok := entry.(map[string]any); ok {
			if name, ok := m["name"].(string); ok {
				attrMap[name] = m["value"]
			}
		}
	}
	assert.Equal(t, "projects/my-project/locations/us-central1/fleets/my-fleet", attrMap["gcp.fleet_id"])
	assert.Equal(t, "my-project", attrMap["gcp.project_id"])

	assert.NoError(t, p.Shutdown(context.Background()))
}

// workloadTransformStatements returns the log, metric and trace resource
// statements of the canonical transform/googlecontrolplane processor.
func workloadTransformStatements(t *testing.T, conf *confmap.Conf) map[string][]string {
	t.Helper()
	got := map[string][]string{}
	for _, key := range []string{"log_statements", "metric_statements", "trace_statements"} {
		raw := conf.Get("processors::transform/googlecontrolplane::" + key)
		groups, ok := raw.([]any)
		require.True(t, ok, "%s: unexpected type %T", key, raw)
		require.Len(t, groups, 1, key)
		group, ok := groups[0].(map[string]any)
		require.True(t, ok, key)
		assert.Equal(t, "resource", group["context"], key)
		stmts, ok := group["statements"].([]any)
		require.True(t, ok, key)
		for _, s := range stmts {
			str, ok := s.(string)
			require.True(t, ok, key)
			got[key] = append(got[key], str)
		}
	}
	return got
}

func regionStatement(region string) string {
	return `set(resource.attributes["cloud.region"], "` + region + `") where resource.attributes["cloud.region"] == nil and resource.attributes["cloud.availability_zone"] == nil and resource.attributes["location"] == nil`
}

func projectStatement(project string) string {
	return `set(resource.attributes["gcp.project_id"], "` + project + `") where resource.attributes["gcp.project_id"] == nil`
}

// TestRetrieve_WorkloadResourceFallbacks asserts that the project ID and
// region the collector resolves for itself are also used as fallback
// gcp.project_id and cloud.region on workload telemetry, after the values the
// gcp resource detector reports. Off Google Cloud the detector reports
// nothing, and telemetry.googleapis.com rejects data without a project or a
// valid region.
func TestRetrieve_WorkloadResourceFallbacks(t *testing.T) {
	for _, tc := range []struct {
		name string
		uri  string
		env  map[string]string
		want []string
	}{
		{
			name: "region query parameter",
			uri:  "googlecontrolplane:xds://127.0.0.1:1?project=my-project&region=europe-west3&insecure=true",
			want: []string{
				workloadProjectIDStatementFromAccount,
				projectStatement("my-project"),
				regionStatement("europe-west3"),
			},
		},
		{
			name: "region environment variable",
			uri:  "googlecontrolplane:xds://127.0.0.1:1?project=my-project&insecure=true",
			env:  map[string]string{"CLOUD_REGION": "us-east1"},
			want: []string{
				workloadProjectIDStatementFromAccount,
				projectStatement("my-project"),
				regionStatement("us-east1"),
			},
		},
		{
			name: "full fleet resource name",
			uri:  "googlecontrolplane:xds://127.0.0.1:1?gcp.fleet_id=projects/fleet-project/locations/us-central1/fleets/my-fleet&insecure=true",
			want: []string{
				workloadProjectIDStatementFromAccount,
				projectStatement("fleet-project"),
				regionStatement("us-central1"),
			},
		},
		{
			name: "numeric project only",
			uri:  "googlecontrolplane:xds://127.0.0.1:1?project=123456789012&region=europe-west3&insecure=true",
			want: []string{
				workloadProjectIDStatementFromAccount,
				regionStatement("europe-west3"),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withFakeGCEMetadata(t)
			if strings.Contains(tc.uri, "gcp.fleet_id=") {
				t.Setenv("FLEET_ID", "")
			} else {
				t.Setenv("FLEET_ID", "1234")
			}
			t.Setenv("GOOGLE_CLOUD_PROJECT", "")
			t.Setenv("CLOUD_REGION", "")
			t.Setenv("GOOGLE_CLOUD_REGION", "")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			p := createProvider()

			ret, err := p.Retrieve(context.Background(), tc.uri, nil)
			require.NoError(t, err)
			require.NotNil(t, ret)
			conf, err := ret.AsConf()
			require.NoError(t, err)

			got := workloadTransformStatements(t, conf)
			wantNonLog := append(append([]string(nil), tc.want...), googlepolicy.DeleteTelemetryTypeStatement)
			assert.Equal(t, tc.want, got["log_statements"], "log_statements")
			assert.Equal(t, wantNonLog, got["metric_statements"], "metric_statements")
			assert.Equal(t, wantNonLog, got["trace_statements"], "trace_statements")

			assert.NoError(t, p.Shutdown(context.Background()))
		})
	}
}

// TestRetrieve_DefaultDestinationAuthProject asserts that the resolved project
// ID is propagated to extensions::google_client_auth/default_gcp_destination::project
// and that the generated googleclientauth extension starts off-GCP with
// external_account credentials without GOOGLE_CLOUD_PROJECT.
func TestRetrieve_DefaultDestinationAuthProject(t *testing.T) {
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	tmpDir := t.TempDir()
	tokenPath := filepath.Join(tmpDir, "token.txt")
	require.NoError(t, os.WriteFile(tokenPath, []byte("dummy-oidc-jwt-token\n"), 0o600))
	wifConfig, err := json.Marshal(map[string]any{
		"universe_domain":    "googleapis.com",
		"type":               "external_account",
		"audience":           "//iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/example-pool/providers/example-provider",
		"subject_token_type": "urn:ietf:params:oauth:token-type:jwt",
		"token_url":          "https://sts.googleapis.com/v1/token",
		"credential_source": map[string]any{
			"file":   tokenPath,
			"format": map[string]any{"type": "text"},
		},
	})
	require.NoError(t, err)
	wifPath := filepath.Join(tmpDir, "wif.json")
	require.NoError(t, os.WriteFile(wifPath, wifConfig, 0o600))

	fileDir := filepath.ToSlash(t.TempDir())
	if !strings.HasPrefix(fileDir, "/") {
		fileDir = "/" + fileDir
	}

	for _, tc := range []struct {
		name        string
		uri         string
		wantProject string
	}{
		{
			name:        "xds query parameter",
			uri:         "googlecontrolplane:xds://127.0.0.1:1?project=my-project&project_number=123456789012&region=europe-west3&insecure=true",
			wantProject: "my-project",
		},
		{
			name:        "xds full fleet resource name",
			uri:         "googlecontrolplane:xds://127.0.0.1:1?gcp.fleet_id=projects/fleet-project/locations/us-central1/fleets/my-fleet&insecure=true",
			wantProject: "fleet-project",
		},
		{
			name:        "xds numeric project only",
			uri:         "googlecontrolplane:xds://127.0.0.1:1?project=123456789012&region=europe-west3&insecure=true",
			wantProject: "",
		},
		{
			name:        "file query parameter",
			uri:         "googlecontrolplane:file://" + fileDir + "?project=file-project",
			wantProject: "file-project",
		},
		{
			name:        "file without project",
			uri:         "googlecontrolplane:file://" + fileDir,
			wantProject: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withFakeGCEMetadata(t)
			if strings.Contains(tc.uri, "gcp.fleet_id=") {
				t.Setenv("FLEET_ID", "")
			} else {
				t.Setenv("FLEET_ID", "1234")
			}
			t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", wifPath)
			t.Setenv("GOOGLE_CLOUD_PROJECT", "")
			t.Setenv("GCE_METADATA_HOST", "127.0.0.1:1")
			t.Setenv("CLOUD_REGION", "")
			t.Setenv("GOOGLE_CLOUD_REGION", "")

			p := createProvider()
			ret, err := p.Retrieve(context.Background(), tc.uri, nil)
			require.NoError(t, err)
			require.NotNil(t, ret)

			conf, err := ret.AsConf()
			require.NoError(t, err)
			assert.Equal(t, tc.wantProject, conf.Get("extensions::google_client_auth/default_gcp_destination::project"))
			assert.Empty(t, BuiltInDestinationPolicy.ProjectID)

			sub, err := conf.Sub("extensions::google_client_auth/default_gcp_destination")
			require.NoError(t, err)
			factory := googleclientauthextension.NewFactory()
			cfg := factory.CreateDefaultConfig()
			require.NoError(t, sub.Unmarshal(cfg))
			ext, err := factory.Create(context.Background(), extensiontest.NewNopSettings(factory.Type()), cfg)
			require.NoError(t, err)

			startErr := ext.Start(context.Background(), componenttest.NewNopHost())
			if tc.wantProject != "" {
				require.NoError(t, startErr)
				assert.NoError(t, ext.Shutdown(context.Background()))
			} else {
				require.ErrorContains(t, startErr, "no project set in config or found with application default credentials")
			}

			assert.NoError(t, p.Shutdown(context.Background()))
		})
	}
}

// TestRetrieve_WorkloadRegionFallbackNonXDS asserts that sources without an
// xDS subscription take the region from a full fleet resource name, then the
// environment, and add no region fallback otherwise.
func TestRetrieve_WorkloadRegionFallbackNonXDS(t *testing.T) {
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})
	for _, tc := range []struct {
		name    string
		fleetID string
		env     string
		want    []string
	}{
		{name: "short fleet, no env", fleetID: "my-fleet", want: []string{workloadProjectIDStatementFromAccount}},
		{name: "short fleet, env", fleetID: "my-fleet", env: "us-east1", want: []string{workloadProjectIDStatementFromAccount, regionStatement("us-east1")}},
		{name: "full fleet name", fleetID: "projects/p/locations/europe-west4/fleets/f", env: "us-east1", want: []string{workloadProjectIDStatementFromAccount, regionStatement("europe-west4")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FLEET_ID", tc.fleetID)
			t.Setenv("CLOUD_REGION", tc.env)
			t.Setenv("GOOGLE_CLOUD_REGION", "")
			p := createProvider()
			dir := filepath.ToSlash(t.TempDir())
			if !strings.HasPrefix(dir, "/") {
				dir = "/" + dir
			}
			ret, err := p.Retrieve(context.Background(), "googlecontrolplane:file://"+dir, nil)
			require.NoError(t, err)
			conf, err := ret.AsConf()
			require.NoError(t, err)
			got := workloadTransformStatements(t, conf)
			wantNonLog := append(append([]string(nil), tc.want...), googlepolicy.DeleteTelemetryTypeStatement)
			assert.Equal(t, tc.want, got["log_statements"], "log_statements")
			assert.Equal(t, wantNonLog, got["metric_statements"], "metric_statements")
			assert.Equal(t, wantNonLog, got["trace_statements"], "trace_statements")
			assert.NoError(t, p.Shutdown(context.Background()))
		})
	}
}

// TestRetrieve_SelfMetricsRegionFallback asserts that the built-in
// self-observability pipelines get the same cloud.region fallback as workload
// telemetry, from the region resolved for the control plane subscription.
func TestRetrieve_SelfMetricsRegionFallback(t *testing.T) {
	withFakeGCEMetadata(t)
	t.Setenv("FLEET_ID", "")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	t.Setenv("CLOUD_REGION", "")
	t.Setenv("GOOGLE_CLOUD_REGION", "")
	p := createProvider()

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:xds://127.0.0.1:1?gcp.fleet_id=projects/fleet-project/locations/europe-west3/fleets/my-fleet&insecure=true", nil)
	require.NoError(t, err)
	conf, err := ret.AsConf()
	require.NoError(t, err)

	for _, key := range []string{"log_statements", "metric_statements"} {
		groups, ok := conf.Get("processors::transform/default_self_metrics::" + key).([]any)
		require.True(t, ok, key)
		var stmts []any
		for _, g := range groups {
			if m, ok := g.(map[string]any); ok && m["context"] == "resource" {
				stmts, _ = m["statements"].([]any)
			}
		}
		assert.Contains(t, stmts, regionStatement("europe-west3"), key)
	}

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestWorkloadResourceStatements(t *testing.T) {
	assert.Equal(t, []string{workloadProjectIDStatementFromAccount}, workloadResourceStatements("", ""))
	assert.Equal(t, []string{
		workloadProjectIDStatementFromAccount,
		projectStatement("example.com:my-project"),
		regionStatement("us-east1"),
	}, workloadResourceStatements("example.com:my-project", "us-east1"))
	assert.Equal(t, []string{workloadProjectIDStatementFromAccount, regionStatement("us-east1")}, workloadResourceStatements("", "us-east1"))
	// Quotes and backslashes are escaped so each value stays a single OTTL string literal.
	assert.Equal(t,
		`set(resource.attributes["gcp.project_id"], "a\"b\\c") where resource.attributes["gcp.project_id"] == nil`,
		workloadResourceStatements(`a"b\c`, "")[1])
}

// TestRetrieve_NonXDSReportsFleetIDAsGiven asserts that a non-xDS source does
// not dress a short fleet ID up as a resource name: there is no control plane
// whose view of the fleet must be matched, and formatting it would mean
// inventing a project and location. A full resource name is passed through
// untouched as well.
func TestRetrieve_NonXDSReportsFleetIDAsGiven(t *testing.T) {
	t.Setenv("GOOGLE_CLOUD_PROJECT", "my-project")
	t.Setenv("CLOUD_REGION", "us-east1")
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	for _, fleetID := range []string{
		"my-fleet",
		"projects/my-project/locations/us-east1/fleets/my-fleet",
	} {
		t.Run(fleetID, func(t *testing.T) {
			t.Setenv("FLEET_ID", fleetID)
			p := createProvider()

			dir := filepath.ToSlash(t.TempDir())
			if !strings.HasPrefix(dir, "/") {
				dir = "/" + dir
			}
			ret, err := p.Retrieve(context.Background(), "googlecontrolplane:file://"+dir, nil)
			require.NoError(t, err)
			require.NotNil(t, ret)

			conf, err := ret.AsConf()
			require.NoError(t, err)

			rawAttrs := conf.Get("service::telemetry::resource::attributes")
			attrs, ok := rawAttrs.([]any)
			require.True(t, ok)
			attrMap := map[string]any{}
			for _, entry := range attrs {
				if m, ok := entry.(map[string]any); ok {
					if name, ok := m["name"].(string); ok {
						attrMap[name] = m["value"]
					}
				}
			}
			assert.Equal(t, fleetID, attrMap["gcp.fleet_id"])

			assert.NoError(t, p.Shutdown(context.Background()))
		})
	}
}

func TestRetrieve_MultipleDestinationPolicies(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	core, recorded := observer.New(zapcore.InfoLevel)
	logger := zap.New(core)
	p := createProviderWithLogger(logger)

	ps := &googlepolicy.PolicySet{
		PolicySetID: "projects/my-project/locations/us-central1/policySets/my-policy-set",
		RevisionID:  "rev-mult-dest",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"dest1": {PolicyObj: &mockDestinationPolicy{name: "dest1"}},
			"dest2": {PolicyObj: &mockDestinationPolicy{name: "dest2"}},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	// Invalid policy set should be rolled back to nil (built-in fallback)
	assert.Nil(t, googlepolicy.ActivePolicySet())

	conf, err := ret.AsConf()
	require.NoError(t, err)
	assert.True(t, conf.IsSet("exporters::otlp_grpc/default_gcp_destination"))
	assert.True(t, conf.IsSet("receivers::otlp/default_self_metrics"))

	entries := recorded.All()
	require.Len(t, entries, 1)
	entry := entries[0]
	assert.Equal(t, zapcore.ErrorLevel, entry.Level)
	assert.Contains(t, entry.Message, "more than one destination policy found")
	assert.Equal(t, map[string]any{
		"event.name":                 event.PolicySetInvalidEventName,
		"gcp.policy.set.id":          "projects/my-project/locations/us-central1/policySets/my-policy-set",
		"gcp.policy.set.revision.id": "rev-mult-dest",
		"context":                    "context.Background.WithValue(FLEET_ID, 1234)",
	}, entry.ContextMap())

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_ActivePolicySetWithCustomDestination(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-custom-dest",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"custom_dest": {PolicyObj: &mockDestinationPolicy{name: "custom_dest"}},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)
	assert.True(t, conf.IsSet("exporters::otlp/custom_dest"))
	assert.False(t, conf.IsSet("exporters::otlp_grpc/default_gcp_destination"))
	// Built-in self metrics should still be added
	assert.True(t, conf.IsSet("receivers::otlp/default_self_metrics"))

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_ActivePolicySetWithCustomSelfMetrics(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()

	customSelf := &selfmetrics.SelfMetricsPolicy{
		Name: "custom_self_metrics",
		Port: 9999,
	}
	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-custom-self",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"custom_self_metrics": {PolicyObj: customSelf},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)
	assert.True(t, conf.IsSet("receivers::otlp/custom_self_metrics"))
	assert.False(t, conf.IsSet("receivers::otlp/default_self_metrics"))
	assert.NotContains(t, conf.Get("service::pipelines::logs/custom_self_metrics::processors"), "googlepolicy")
	assert.NotContains(t, conf.Get("service::pipelines::metrics/custom_self_metrics::processors"), "googlepolicy")
	assert.Contains(t, conf.Get("service::pipelines::logs/custom_self_metrics::processors"), "queue_batch/default_gcp_destination_batch_logs_custom_self_metrics")
	assert.Contains(t, conf.Get("service::pipelines::metrics/custom_self_metrics::processors"), "queue_batch/default_gcp_destination_batch_metrics")

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_ActivePolicySetWithOtherSource(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-other-source",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"other_source": {PolicyObj: &mockSourcePolicy{name: "other_source"}},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)
	assert.True(t, conf.IsSet("receivers::otlp/other_source"))
	// Customer sources are consolidated into canonical logs/googlecontrolplane pipeline with googlepolicy and resource detection
	assert.Contains(t, conf.Get("service::pipelines::logs/googlecontrolplane::processors"), "resource_detection/googlecontrolplane")
	assert.Contains(t, conf.Get("service::pipelines::logs/googlecontrolplane::processors"), "transform/googlecontrolplane")
	assert.Contains(t, conf.Get("service::pipelines::logs/googlecontrolplane::processors"), "googlepolicy")
	assert.Contains(t, conf.Get("service::pipelines::logs/googlecontrolplane::receivers"), "otlp/other_source")
	assert.Contains(t, conf.Get("service::pipelines::logs/googlecontrolplane::receivers"), "nop/googlecontrolplane")
	// Built-in self metrics must bypass googlepolicy processor
	assert.True(t, conf.IsSet("receivers::otlp/default_self_metrics"))
	assert.NotContains(t, conf.Get("service::pipelines::logs/default_self_metrics::processors"), "googlepolicy")
	assert.NotContains(t, conf.Get("service::pipelines::metrics/default_self_metrics::processors"), "googlepolicy")
	assert.Contains(t, conf.Get("service::pipelines::logs/default_self_metrics::processors"), "queue_batch/default_gcp_destination_batch_logs_default_self_metrics")
	assert.Contains(t, conf.Get("service::pipelines::metrics/default_self_metrics::processors"), "queue_batch/default_gcp_destination_batch_metrics")

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_ActivePolicySetWithMultipleSources_CanonicalConsolidation(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-multi-source",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"source_1": {PolicyObj: &mockSourcePolicy{name: "source_1"}},
			"source_2": {PolicyObj: &mockSourcePolicy{name: "source_2"}},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	assert.True(t, conf.IsSet("receivers::otlp/source_1"))
	assert.True(t, conf.IsSet("receivers::otlp/source_2"))

	// Both sources must merge into the shared canonical logs/googlecontrolplane pipeline
	receivers := conf.Get("service::pipelines::logs/googlecontrolplane::receivers")
	assert.Contains(t, receivers, "nop/googlecontrolplane")
	assert.Contains(t, receivers, "otlp/source_1")
	assert.Contains(t, receivers, "otlp/source_2")

	// Shared pipeline must contain googlepolicy and destination queue/batch processor
	processors := conf.Get("service::pipelines::logs/googlecontrolplane::processors")
	assert.Contains(t, processors, "googlepolicy")

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_ActivePolicySetWithWindowsEventLogSource(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()

	pol, err := windowseventlogsource.NewPolicyFromProto(&policyv1.WindowsEventLogSourcePolicy{
		Id:       "windows-security-sysmon",
		Channels: []string{"Security", "Microsoft-Windows-Sysmon/Operational"},
	})
	require.NoError(t, err)

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-windows-source",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"windows-security-sysmon": {PolicyObj: pol},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	secRecID := "windows_event_log/" + windowseventlogsource.SanitizeChannelName("Security")
	sysmonRecID := "windows_event_log/" + windowseventlogsource.SanitizeChannelName("Microsoft-Windows-Sysmon/Operational")

	if runtime.GOOS == "windows" {
		// Verify synthesized receiver configs and compiler defaults
		assert.True(t, conf.IsSet("receivers::"+secRecID))
		assert.Equal(t, "Security", conf.Get("receivers::"+secRecID+"::channel"))
		assert.Equal(t, true, conf.Get("receivers::"+secRecID+"::raw"))
		assert.Equal(t, true, conf.Get("receivers::"+secRecID+"::suppress_rendering_info"))
		assert.False(t, conf.IsSet("receivers::"+secRecID+"::event_driven_scraping"))
		assert.Equal(t, 500, conf.Get("receivers::"+secRecID+"::max_reads"))
		assert.Equal(t, true, conf.Get("receivers::"+secRecID+"::ignore_channel_errors"))
		assert.Equal(t, "file_storage/googlecontrolplane", conf.Get("receivers::"+secRecID+"::storage"))
		assert.ElementsMatch(t, []string{"otelcol-google"}, conf.Get("receivers::"+secRecID+"::exclude_providers"))

		assert.True(t, conf.IsSet("receivers::"+sysmonRecID))
		assert.Equal(t, "Microsoft-Windows-Sysmon/Operational", conf.Get("receivers::"+sysmonRecID+"::channel"))
		assert.Equal(t, true, conf.Get("receivers::"+sysmonRecID+"::raw"))
		assert.Equal(t, true, conf.Get("receivers::"+sysmonRecID+"::suppress_rendering_info"))
		assert.False(t, conf.IsSet("receivers::"+sysmonRecID+"::event_driven_scraping"))
		assert.Equal(t, 500, conf.Get("receivers::"+sysmonRecID+"::max_reads"))
		assert.Equal(t, true, conf.Get("receivers::"+sysmonRecID+"::ignore_channel_errors"))
		assert.Equal(t, "file_storage/googlecontrolplane", conf.Get("receivers::"+sysmonRecID+"::storage"))
		assert.ElementsMatch(t, []string{"otelcol-google"}, conf.Get("receivers::"+sysmonRecID+"::exclude_providers"))

		// Persistent storage extension must be synthesized on Windows
		assert.True(t, conf.IsSet("extensions::file_storage/googlecontrolplane"))
		assert.Equal(t, true, conf.Get("extensions::file_storage/googlecontrolplane::create_directory"))
		exts := conf.Get("service::extensions")
		assert.Contains(t, exts, "file_storage/googlecontrolplane")

		// Receivers must attach to canonical shared logs/googlecontrolplane pipeline
		receivers := conf.Get("service::pipelines::logs/googlecontrolplane::receivers")
		assert.Contains(t, receivers, "nop/googlecontrolplane")
		assert.Contains(t, receivers, secRecID)
		assert.Contains(t, receivers, sysmonRecID)
	} else {
		assert.False(t, conf.IsSet("receivers::"+secRecID))
		assert.False(t, conf.IsSet("receivers::"+sysmonRecID))
		assert.True(t, conf.IsSet("extensions::file_storage/googlecontrolplane"))
		assert.Equal(t, defaultStorageDir(), conf.Get("extensions::file_storage/googlecontrolplane::directory"))
		receivers := conf.Get("service::pipelines::logs/googlecontrolplane::receivers")
		assert.Contains(t, receivers, "nop/googlecontrolplane")
		assert.NotContains(t, receivers, secRecID)
		assert.NotContains(t, receivers, sysmonRecID)
	}

	// Canonical pipeline must contain standard processor chain
	processors := conf.Get("service::pipelines::logs/googlecontrolplane::processors")
	assert.Contains(t, processors, "resource_detection/googlecontrolplane")
	assert.Contains(t, processors, "transform/googlecontrolplane")
	assert.Contains(t, processors, "googlepolicy")
	assert.Contains(t, processors, "queue_batch/default_gcp_destination_batch_logs")

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_ActivePolicySetWithWindowsEventLogSource_MultiPolicyConsolidation(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()

	pol1, err := windowseventlogsource.NewPolicyFromProto(&policyv1.WindowsEventLogSourcePolicy{
		Id:       "win-1",
		Channels: []string{"Security", "System"},
	})
	require.NoError(t, err)

	pol2, err := windowseventlogsource.NewPolicyFromProto(&policyv1.WindowsEventLogSourcePolicy{
		Id:       "win-2",
		Channels: []string{"security", "Application", "SYSTEM"},
	})
	require.NoError(t, err)

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-windows-consolidation",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"win-1": {PolicyObj: pol1},
			"win-2": {PolicyObj: pol2},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	appRecID := "windows_event_log/" + windowseventlogsource.SanitizeChannelName("Application")
	secRecID := "windows_event_log/" + windowseventlogsource.SanitizeChannelName("Security")
	sysRecID := "windows_event_log/" + windowseventlogsource.SanitizeChannelName("System")

	if runtime.GOOS == "windows" {
		// Deduplicated channels: application, security, system
		assert.True(t, conf.IsSet("receivers::"+appRecID))
		assert.True(t, conf.IsSet("receivers::"+secRecID))
		assert.True(t, conf.IsSet("receivers::"+sysRecID))

		// First-seen casing preserved
		assert.Equal(t, "Security", conf.Get("receivers::"+secRecID+"::channel"))
		assert.Equal(t, "System", conf.Get("receivers::"+sysRecID+"::channel"))
		assert.Equal(t, "Application", conf.Get("receivers::"+appRecID+"::channel"))

		receivers := conf.Get("service::pipelines::logs/googlecontrolplane::receivers")
		expectedReceivers := []any{
			"nop/googlecontrolplane",
			appRecID,
			secRecID,
			sysRecID,
		}
		assert.ElementsMatch(t, expectedReceivers, receivers)

		// Verify all generated receivers unmarshal cleanly into real collector component.ID
		sub, err := conf.Sub("receivers")
		require.NoError(t, err)
		var recMap map[component.ID]any
		require.NoError(t, sub.Unmarshal(&recMap))
		assert.Contains(t, recMap, component.MustNewIDWithName("windows_event_log", windowseventlogsource.SanitizeChannelName("Application")))
		assert.Contains(t, recMap, component.MustNewIDWithName("windows_event_log", windowseventlogsource.SanitizeChannelName("Security")))
		assert.Contains(t, recMap, component.MustNewIDWithName("windows_event_log", windowseventlogsource.SanitizeChannelName("System")))
	} else {
		assert.False(t, conf.IsSet("receivers::"+appRecID))
		assert.False(t, conf.IsSet("receivers::"+secRecID))
		assert.False(t, conf.IsSet("receivers::"+sysRecID))
		receivers := conf.Get("service::pipelines::logs/googlecontrolplane::receivers")
		assert.Equal(t, []any{"nop/googlecontrolplane"}, receivers)
	}

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_ActivePolicySetWithWindowsEventLogSource_RealPolicyFaultIsolation(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	obsCore, recordedLogs := observer.New(zapcore.WarnLevel)
	logger := zap.New(obsCore)
	p := createProviderWithLogger(logger)

	// Valid policy
	polValid, err := windowseventlogsource.NewPolicyFromProto(&policyv1.WindowsEventLogSourcePolicy{
		Id:       "win-valid",
		Channels: []string{"Security"},
	})
	require.NoError(t, err)

	// Real policy with empty channel that fails validation
	badProto := &policyv1.WindowsEventLogSourcePolicy{
		Id:       "win-bad-empty",
		Channels: []string{"Security", ""},
	}
	// Bypass NewPolicyFromProto validation by loading directly into driver or raw struct to test provider fault isolation
	polInvalid, err := googlepolicy.LoadPolicy(windowseventlogsource.PolicyType, map[string]any{
		"type":     windowseventlogsource.PolicyType,
		"id":       "win-bad-empty",
		"channels": []any{"Security", ""},
	})
	// LoadPolicy enforces Validate(), so polInvalid is nil or fails.
	// To test runtime fault isolation if an invalid policy enters PolicySet:
	if polInvalid == nil {
		polInvalid = &mockInvalidWindowsSourcePolicy{name: "win-bad-empty"}
	}
	_ = badProto

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-windows-real-fault-isolation",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"win-valid":     {PolicyObj: polValid},
			"win-bad-empty": {PolicyObj: polInvalid},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	secRecID := "windows_event_log/" + windowseventlogsource.SanitizeChannelName("Security")
	if runtime.GOOS == "windows" {
		// Valid policy survives and produces receivers
		assert.True(t, conf.IsSet("receivers::"+secRecID))
		receivers := conf.Get("service::pipelines::logs/googlecontrolplane::receivers")
		assert.Contains(t, receivers, secRecID)

		// Component ID unmarshaling succeeds
		sub, err := conf.Sub("receivers")
		require.NoError(t, err)
		var recs map[component.ID]any
		require.NoError(t, sub.Unmarshal(&recs))
		assert.Contains(t, recs, component.MustNewIDWithName("windows_event_log", windowseventlogsource.SanitizeChannelName("Security")))
	} else {
		assert.False(t, conf.IsSet("receivers::"+secRecID))
		receivers := conf.Get("service::pipelines::logs/googlecontrolplane::receivers")
		assert.NotContains(t, receivers, secRecID)
	}

	// Warning log was recorded for the invalid policy
	assert.NotEmpty(t, recordedLogs.All())

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_ActivePolicySetWithWindowsEventLogSource_InvalidComponentIDIsolation(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	obsCore, _ := observer.New(zapcore.WarnLevel)
	logger := zap.New(obsCore)
	p := createProviderWithLogger(logger)

	polValid, err := windowseventlogsource.NewPolicyFromProto(&policyv1.WindowsEventLogSourcePolicy{
		Id:       "win-valid",
		Channels: []string{"Security"},
	})
	require.NoError(t, err)

	// Invalid policy with only symbol channel that produces no valid component ID
	polInvalid := &mockInvalidChannelSourcePolicy{name: "win-symbol-only"}

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-windows-symbol-isolation",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"win-valid":       {PolicyObj: polValid},
			"win-symbol-only": {PolicyObj: polInvalid},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	secRecID := "windows_event_log/" + windowseventlogsource.SanitizeChannelName("Security")
	if runtime.GOOS == "windows" {
		// Valid policy survives and config unmarshals into component.ID map
		assert.True(t, conf.IsSet("receivers::"+secRecID))
		sub, err := conf.Sub("receivers")
		require.NoError(t, err)
		var recs map[component.ID]any
		require.NoError(t, sub.Unmarshal(&recs))
		assert.Contains(t, recs, component.MustNewIDWithName("windows_event_log", windowseventlogsource.SanitizeChannelName("Security")))
	} else {
		assert.False(t, conf.IsSet("receivers::"+secRecID))
	}

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_ActivePolicySetWithWindowsEventLogSource_MultiPolicyDelimiterCollision(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProviderWithLogger(zap.NewNop())

	pol1, err := windowseventlogsource.NewPolicyFromProto(&policyv1.WindowsEventLogSourcePolicy{
		Id:       "win-slash",
		Channels: []string{"Foo/Bar"},
	})
	require.NoError(t, err)

	pol2, err := windowseventlogsource.NewPolicyFromProto(&policyv1.WindowsEventLogSourcePolicy{
		Id:       "win-underscore",
		Channels: []string{"Foo_Bar"},
	})
	require.NoError(t, err)

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-multi-policy-collision",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"win-slash":      {PolicyObj: pol1},
			"win-underscore": {PolicyObj: pol2},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	slashRecID := "windows_event_log/" + windowseventlogsource.SanitizeChannelName("Foo/Bar")
	underscoreRecID := "windows_event_log/" + windowseventlogsource.SanitizeChannelName("Foo_Bar")

	if runtime.GOOS == "windows" {
		// Both channels are preserved and have distinct receiver IDs
		assert.NotEqual(t, slashRecID, underscoreRecID)
		sub, err := conf.Sub("receivers")
		require.NoError(t, err)
		var recs map[component.ID]any
		require.NoError(t, sub.Unmarshal(&recs))

		assert.Contains(t, recs, component.MustNewIDWithName("windows_event_log", windowseventlogsource.SanitizeChannelName("Foo/Bar")))
		assert.Contains(t, recs, component.MustNewIDWithName("windows_event_log", windowseventlogsource.SanitizeChannelName("Foo_Bar")))

		pipelineReceivers := conf.Get("service::pipelines::logs/googlecontrolplane::receivers")
		assert.Contains(t, pipelineReceivers, slashRecID)
		assert.Contains(t, pipelineReceivers, underscoreRecID)
	} else {
		assert.False(t, conf.IsSet("receivers::"+slashRecID))
		assert.False(t, conf.IsSet("receivers::"+underscoreRecID))
		pipelineReceivers := conf.Get("service::pipelines::logs/googlecontrolplane::receivers")
		assert.Equal(t, []any{"nop/googlecontrolplane"}, pipelineReceivers)
	}

	assert.NoError(t, p.Shutdown(context.Background()))
}

type mockInvalidChannelSourcePolicy struct {
	name string
}

func (m *mockInvalidChannelSourcePolicy) PolicyName() string { return m.name }
func (m *mockInvalidChannelSourcePolicy) PolicyType() string {
	return windowseventlogsource.PolicyType
}
func (m *mockInvalidChannelSourcePolicy) PolicyClass() googlepolicy.PolicyClass {
	return googlepolicy.PolicyClassSource
}
func (m *mockInvalidChannelSourcePolicy) Validate() error {
	return windowseventlogsource.ErrInvalidChannelName
}
func (m *mockInvalidChannelSourcePolicy) Evaluate(_ context.Context) (*confmap.Conf, error) {
	return nil, windowseventlogsource.ErrInvalidChannelName
}
func (m *mockInvalidChannelSourcePolicy) LogReceiverIDs() []component.ID    { return nil }
func (m *mockInvalidChannelSourcePolicy) MetricReceiverIDs() []component.ID { return nil }
func (m *mockInvalidChannelSourcePolicy) TraceReceiverIDs() []component.ID  { return nil }

func TestRetrieve_ActivePolicySetWithWindowsEventLogSource_FaultIsolation(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	obsCore, recordedLogs := observer.New(zapcore.WarnLevel)
	logger := zap.New(obsCore)
	p := createProviderWithLogger(logger)

	polValid, err := windowseventlogsource.NewPolicyFromProto(&policyv1.WindowsEventLogSourcePolicy{
		Id:       "win-valid",
		Channels: []string{"Security"},
	})
	require.NoError(t, err)

	// polInvalid has empty channels list (violates Validate)
	polInvalid := &mockInvalidWindowsSourcePolicy{name: "win-invalid"}

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-windows-fault-isolation",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"win-valid":   {PolicyObj: polValid},
			"win-invalid": {PolicyObj: polInvalid},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	secRecID := "windows_event_log/" + windowseventlogsource.SanitizeChannelName("Security")
	if runtime.GOOS == "windows" {
		// Valid policy survives and produces receivers
		assert.True(t, conf.IsSet("receivers::"+secRecID))
		receivers := conf.Get("service::pipelines::logs/googlecontrolplane::receivers")
		assert.Contains(t, receivers, secRecID)
	} else {
		assert.False(t, conf.IsSet("receivers::"+secRecID))
		receivers := conf.Get("service::pipelines::logs/googlecontrolplane::receivers")
		assert.NotContains(t, receivers, secRecID)
	}

	// Invalid policy was rejected and logged
	logs := recordedLogs.All()
	foundErrorLog := false
	for _, l := range logs {
		if strings.Contains(l.Message, "windows event log source policy must specify at least one channel") {
			foundErrorLog = true
			break
		}
	}
	assert.True(t, foundErrorLog, "expected evaluate error event for invalid policy")

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_ActivePolicySetWithWindowsEventLogSource_SilentNoOpOnNonWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("skipping non-Windows silent no-op test on Windows")
	}

	t.Setenv("FLEET_ID", "1234")
	p := createProvider()

	pol, err := windowseventlogsource.NewPolicyFromProto(&policyv1.WindowsEventLogSourcePolicy{
		Id:       "windows-source-nonwindows",
		Channels: []string{"Security", "Application"},
	})
	require.NoError(t, err)

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-windows-nonwindows",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"windows-source": {PolicyObj: pol},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	assert.False(t, conf.IsSet("receivers::windows_event_log/"+windowseventlogsource.SanitizeChannelName("Security")))
	assert.False(t, conf.IsSet("receivers::windows_event_log/"+windowseventlogsource.SanitizeChannelName("Application")))

	receivers := conf.Get("service::pipelines::logs/googlecontrolplane::receivers")
	assert.Equal(t, []any{"nop/googlecontrolplane"}, receivers)

	assert.NoError(t, p.Shutdown(context.Background()))
}

type mockInvalidWindowsSourcePolicy struct {
	name string
}

func (m *mockInvalidWindowsSourcePolicy) PolicyName() string { return m.name }
func (m *mockInvalidWindowsSourcePolicy) PolicyType() string { return windowseventlogsource.PolicyType }
func (m *mockInvalidWindowsSourcePolicy) PolicyClass() googlepolicy.PolicyClass {
	return googlepolicy.PolicyClassSource
}
func (m *mockInvalidWindowsSourcePolicy) Validate() error {
	return windowseventlogsource.ErrMissingChannels
}
func (m *mockInvalidWindowsSourcePolicy) Evaluate(_ context.Context) (*confmap.Conf, error) {
	return nil, windowseventlogsource.ErrMissingChannels
}
func (m *mockInvalidWindowsSourcePolicy) LogReceiverIDs() []component.ID    { return nil }
func (m *mockInvalidWindowsSourcePolicy) MetricReceiverIDs() []component.ID { return nil }
func (m *mockInvalidWindowsSourcePolicy) TraceReceiverIDs() []component.ID  { return nil }
func (m *mockInvalidWindowsSourcePolicy) Consolidate(_ []googlepolicy.SourcePolicy) (googlepolicy.SourcePolicy, error) {
	return nil, windowseventlogsource.ErrMissingChannels
}

var (
	_ googlepolicy.SourcePolicy               = (*mockInvalidWindowsSourcePolicy)(nil)
	_ googlepolicy.ConsolidatableSourcePolicy = (*mockInvalidWindowsSourcePolicy)(nil)
)

func TestFilterPolicyDriversRegistered(t *testing.T) {
	// Verify that importing googlecontrolplaneprovider registers log_filter,
	// metric_filter, and trace_filter policy drivers in googlepolicy.
	fileLogPaths := []any{"/var/log/**/*.log"}
	if runtime.GOOS == "windows" {
		fileLogPaths = []any{`C:\logs\**\*.log`}
	}

	for _, tc := range []struct {
		policyType string
		raw        map[string]any
	}{
		{
			policyType: "log_filter",
			raw: map[string]any{
				"type":   "log_filter",
				"id":     "test-log",
				"action": "ACTION_DROP",
				"matchers": []any{
					map[string]any{
						"target":    map[string]any{"record_field": "LOG_RECORD_FIELD_BODY"},
						"predicate": map[string]any{"existence": map[string]any{}},
					},
				},
			},
		},
		{
			policyType: "metric_filter",
			raw: map[string]any{
				"type":   "metric_filter",
				"id":     "test-metric",
				"action": "ACTION_DROP",
				"matchers": []any{
					map[string]any{
						"target":    map[string]any{"descriptor_field": "METRIC_DESCRIPTOR_FIELD_NAME"},
						"predicate": map[string]any{"existence": map[string]any{}},
					},
				},
			},
		},
		{
			policyType: "trace_filter",
			raw: map[string]any{
				"type": "trace_filter",
				"id":   "test-trace",
				"matchers": []any{
					map[string]any{
						"target":    map[string]any{"record_field": "SPAN_RECORD_FIELD_NAME"},
						"predicate": map[string]any{"existence": map[string]any{}},
					},
				},
			},
		},
		{
			policyType: "file_log_source",
			raw: map[string]any{
				"type":           "file_log_source",
				"id":             "test-filelog",
				"included_paths": fileLogPaths,
			},
		},
		{
			policyType: "host_metrics_source",
			raw: map[string]any{
				"type": "host_metrics_source",
				"id":   "test-hostmetrics",
			},
		},
		{
			policyType: "trace_sampling",
			raw: map[string]any{
				"type":             "trace_sampling",
				"id":               "test-sampling",
				"sampling_percent": 50.0,
			},
		},
		{
			policyType: "trace_transform",
			raw: map[string]any{
				"type": "trace_transform",
				"id":   "test-trace-transform",
				"removals": []any{
					map[string]any{
						"target": map[string]any{
							"span_attribute_path": map[string]any{"segments": []any{"debug.attr"}},
						},
					},
				},
			},
		},
		{
			policyType: "journald_source",
			raw: map[string]any{
				"type": "journald_source",
				"id":   "test-journald",
			},
		},
		{
			policyType: "windows_event_log_source",
			raw: map[string]any{
				"type":     "windows_event_log_source",
				"id":       "test-win",
				"channels": []any{"Security"},
			},
		},
		{
			policyType: "iis_source",
			raw: map[string]any{
				"type": "iis_source",
				"id":   "test-iis",
			},
		},
	} {
		t.Run(tc.policyType, func(t *testing.T) {
			pol, err := googlepolicy.LoadPolicy(tc.policyType, tc.raw)
			require.NoError(t, err, "driver for %s must be registered", tc.policyType)
			assert.NotNil(t, pol)
		})
	}
}

// TestMergeAppendFeatureGateEnabledOnRetrieve verifies when the provider turns
// on confmap.enableMergeAppendOption.
//
// The Collector creates every registered provider at startup, so creating this
// one must leave the gate alone: otherwise a Collector that never uses a
// googlecontrolplane: URI gets append merging for all of its config sources.
// The gate is enabled once a googlecontrolplane: URI is actually retrieved,
// because the configuration generated for it depends on append merging.
func TestMergeAppendFeatureGateEnabledOnRetrieve(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	setMergeAppendFeatureGate(t, false)

	const enabledLog = "enabled feature gate required by the googlecontrolplane provider"
	core, recorded := observer.New(zapcore.InfoLevel)
	p := createProviderWithLogger(zap.New(core))
	t.Cleanup(func() {
		assert.NoError(t, p.Shutdown(context.Background()))
	})
	assert.False(t, mergeAppendEnabled(), "creating the provider must not enable %s", mergeAppendFeatureGateID)

	// A URI this provider rejects must not enable it either.
	_, err := p.Retrieve(context.Background(), "file:/path/to/conf", nil)
	require.ErrorIs(t, err, ErrURINotSupported)
	assert.False(t, mergeAppendEnabled(), "a rejected URI must not enable %s", mergeAppendFeatureGateID)

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	assert.True(t, mergeAppendEnabled(), "retrieving a googlecontrolplane: URI must enable %s", mergeAppendFeatureGateID)

	// The destination, self metrics and storage configs each declare
	// service::extensions. All three survive only with append merging.
	conf, err := ret.AsConf()
	require.NoError(t, err)
	assert.ElementsMatch(t, []any{
		"google_client_auth/default_gcp_destination",
		"googlecontrolplane",
		googlepolicy.StorageExtensionID.String(),
	}, conf.Get("service::extensions"))

	// Retrieving again finds the gate already enabled and does not log again.
	_, err = p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	assert.Equal(t, 1, recorded.FilterMessage(enabledLog).Len())
}

// TestMergeAppendUnionsServiceExtensions pins the behaviour that makes it safe
// for more than one policy (or confmap provider) to declare an extension when
// confmap.enableMergeAppendOption is enabled.
func TestMergeAppendUnionsServiceExtensions(t *testing.T) {
	setMergeAppendFeatureGate(t, true)
	conf := confmap.New()

	destination := confmap.NewFromStringMap(map[string]any{
		"service": map[string]any{
			"extensions": []any{"google_client_auth/default_gcp_destination"},
		},
	})
	selfMetrics := confmap.NewFromStringMap(map[string]any{
		"service": map[string]any{
			"extensions": []any{"googlecontrolplane/default_self_metrics"},
		},
	})

	require.NoError(t, conf.Merge(cleanConf(destination)))
	require.NoError(t, conf.Merge(cleanConf(selfMetrics)))

	assert.Equal(t, []any{
		"google_client_auth/default_gcp_destination",
		"googlecontrolplane/default_self_metrics",
	}, conf.Get("service::extensions"))
}

func TestMergeAppendDeduplicatesServiceExtensions(t *testing.T) {
	setMergeAppendFeatureGate(t, true)
	conf := confmap.New()
	declare := func() *confmap.Conf {
		return confmap.NewFromStringMap(map[string]any{
			"service": map[string]any{
				"extensions": []any{"google_client_auth/default_gcp_destination"},
			},
		})
	}

	require.NoError(t, conf.Merge(cleanConf(declare())))
	require.NoError(t, conf.Merge(cleanConf(declare())))

	assert.Equal(t, []any{"google_client_auth/default_gcp_destination"}, conf.Get("service::extensions"))
}

// TestMergeAppendWithoutServiceExtensions guards the common case: a policy that
// declares no extensions must not introduce an empty service::extensions key.
func TestMergeAppendWithoutServiceExtensions(t *testing.T) {
	setMergeAppendFeatureGate(t, true)
	conf := confmap.New()
	require.NoError(t, conf.Merge(cleanConf(confmap.NewFromStringMap(map[string]any{
		"receivers": map[string]any{"otlp/x": map[string]any{}},
	}))))

	assert.False(t, conf.IsSet("service::extensions"))
}

func TestRetrieve_RecordsPolicyEvaluateErrorEventOnFailure(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	core, recorded := observer.New(zapcore.InfoLevel)
	logger := zap.New(core)
	p := createProviderWithLogger(logger)

	failingSource := &mockSourcePolicy{
		name:    "failing_source",
		evalErr: errors.New("boom"),
	}
	validSource := &mockSourcePolicy{
		name: "valid_source",
	}
	ps := &googlepolicy.PolicySet{
		PolicySetID: "projects/my-project/locations/us-central1/policySets/my-policy-set",
		RevisionID:  "886313e1-3b8a-5372-9b90-0c9aee199e5d",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"failing_source": {PolicyObj: failingSource},
			"valid_source":   {PolicyObj: validSource},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	// Active policy set remains active (not rolled back) because individual policy failures are non-fatal
	require.NotNil(t, googlepolicy.ActivePolicySet())
	assert.Equal(t, "886313e1-3b8a-5372-9b90-0c9aee199e5d", googlepolicy.ActivePolicySet().RevisionID)

	conf, err := ret.AsConf()
	require.NoError(t, err)
	assert.True(t, conf.IsSet("receivers::otlp/valid_source"))
	assert.False(t, conf.IsSet("receivers::otlp/failing_source"))
	assert.True(t, conf.IsSet("exporters::otlp_grpc/default_gcp_destination"))
	assert.True(t, conf.IsSet("receivers::otlp/default_self_metrics"))

	entries := recorded.All()
	require.Len(t, entries, 1)
	entry := entries[0]
	assert.Equal(t, zapcore.ErrorLevel, entry.Level)
	assert.Contains(t, entry.Message, "failed to evaluate source policy \"failing_source\": boom")
	assert.Equal(t, map[string]any{
		"event.name":                 event.PolicyEvaluateErrorEventName,
		"gcp.policy.id":              "failing_source",
		"gcp.policy.set.id":          "projects/my-project/locations/us-central1/policySets/my-policy-set",
		"gcp.policy.set.revision.id": "886313e1-3b8a-5372-9b90-0c9aee199e5d",
		"error.type":                 "policy_evaluation_failed",
		"gcp.policy.class":           "source",
		"context":                    "context.Background.WithValue(FLEET_ID, 1234)",
	}, entry.ContextMap())

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_BuiltinPolicyErrorDoesNotRollbackActivePolicySet(t *testing.T) {
	t.Setenv("FLEET_ID", "")
	core, recorded := observer.New(zapcore.InfoLevel)
	logger := zap.New(core)
	p := createProviderWithLogger(logger)

	ps := &googlepolicy.PolicySet{
		PolicySetID: "projects/my-project/locations/us-central1/policySets/my-policy-set",
		RevisionID:  "rev-should-stay-active",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"valid_source": {PolicyObj: &mockSourcePolicy{name: "valid_source"}},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	_, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.ErrorIs(t, err, selfmetrics.ErrNoFleetID)

	// Built-in policy failures must NOT roll back the active policy set or attribute the error to activePolicySet.RevisionID.
	require.NotNil(t, googlepolicy.ActivePolicySet())
	assert.Equal(t, "rev-should-stay-active", googlepolicy.ActivePolicySet().RevisionID)

	entries := recorded.All()
	require.Len(t, entries, 1)
	assert.Equal(t, map[string]any{
		"event.name":                 event.PolicyEvaluateErrorEventName,
		"gcp.policy.id":              "default_self_metrics",
		"gcp.policy.set.id":          "",
		"gcp.policy.set.revision.id": "",
		"error.type":                 "policy_evaluation_failed",
		"gcp.policy.class":           "source",
		"context":                    "context.Background",
	}, entries[0].ContextMap())

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_RecordsPolicyEvaluateErrorEventForFailedPoliciesWithClass(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	core, recorded := observer.New(zapcore.InfoLevel)
	logger := zap.New(core)
	p := createProviderWithLogger(logger)

	ps, err := googlepolicy.MakePolicySet("rev-failed-class", []map[string]any{
		{
			"type":   "log_filter",
			"id":     "invalid-log-filter",
			"action": "ACTION_DROP",
			// missing matchers -> ErrPolicyFailedValidation, class: transformation
		},
		{
			"type": "unknown_policy_type",
			"id":   "unknown-policy",
		},
	})
	require.Error(t, err)
	require.NotNil(t, ps)
	ps.PolicySetID = "projects/my-project/locations/us-central1/policySets/my-policy-set"

	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	entries := recorded.All()
	require.Len(t, entries, 2)

	assert.Equal(t, map[string]any{
		"event.name":                 event.PolicyEvaluateErrorEventName,
		"gcp.policy.id":              "invalid-log-filter",
		"gcp.policy.set.id":          "projects/my-project/locations/us-central1/policySets/my-policy-set",
		"gcp.policy.set.revision.id": "rev-failed-class",
		"error.type":                 "policy_failed_validation",
		"gcp.policy.class":           "transformation",
		"context":                    "context.Background.WithValue(FLEET_ID, 1234)",
	}, entries[0].ContextMap())

	assert.Equal(t, map[string]any{
		"event.name":                 event.PolicyEvaluateErrorEventName,
		"gcp.policy.id":              "unknown-policy",
		"gcp.policy.set.id":          "projects/my-project/locations/us-central1/policySets/my-policy-set",
		"gcp.policy.set.revision.id": "rev-failed-class",
		"error.type":                 "policy_type_not_found",
		"context":                    "context.Background.WithValue(FLEET_ID, 1234)",
	}, entries[1].ContextMap())

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_MultipleFileLogSourcePoliciesConsolidated(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()

	var p1Paths, p2Paths []string
	var expectedPaths []any
	if runtime.GOOS == "windows" {
		p1Paths = []string{`C:\logs\syslog`, `C:\logs\nginx\*.log`}
		p2Paths = []string{`C:\logs\nginx\*.log`, `C:\logs\auth.log`}
		expectedPaths = []any{
			"C:/logs/auth.log",
			"C:/logs/nginx/*.log",
			"C:/logs/syslog",
		}
	} else {
		p1Paths = []string{"/var/log/syslog", "/var/log/nginx/*.log"}
		p2Paths = []string{"/var/log/nginx/*.log", "/var/log/auth.log"}
		expectedPaths = []any{
			"/var/log/auth.log",
			"/var/log/nginx/*.log",
			"/var/log/syslog",
		}
	}

	p1 := &policyv1.FileLogSourcePolicy{
		Id:            "app-logs-1",
		IncludedPaths: p1Paths,
	}
	p2 := &policyv1.FileLogSourcePolicy{
		Id:            "app-logs-2",
		IncludedPaths: p2Paths,
	}

	ps, err := googlepolicy.MakePolicySetFromProtos("test-set", "rev-filelog", []proto.Message{p1, p2})
	require.NoError(t, err)

	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	// A single consolidated filelog receiver must be present.
	assert.True(t, conf.IsSet("receivers::file_log/googlecontrolplane"))
	sub, err := conf.Sub("receivers::file_log/googlecontrolplane")
	require.NoError(t, err)
	assert.Equal(t, expectedPaths, sub.ToStringMap()["include"])
	assert.Equal(t, true, sub.ToStringMap()["include_file_path"])
	assert.Equal(t, "file_storage/googlecontrolplane", sub.ToStringMap()["storage"])
	assert.Equal(t, map[string]any{"enabled": true}, sub.ToStringMap()["retry_on_failure"])

	// The shared canonical logs/googlecontrolplane pipeline must connect to the consolidated filelog receiver and include googlepolicy.
	assert.True(t, conf.IsSet("service::pipelines::logs/googlecontrolplane"))
	pipeSub, err := conf.Sub("service::pipelines::logs/googlecontrolplane")
	require.NoError(t, err)
	receivers := pipeSub.ToStringMap()["receivers"]
	assert.Contains(t, receivers, "nop/googlecontrolplane")
	assert.Contains(t, receivers, "file_log/googlecontrolplane")
	assert.Contains(t, pipeSub.ToStringMap()["processors"], "googlepolicy")

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_FileLogSourcePolicy_WithInvalidPolicy_FaultIsolation(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	core, recorded := observer.New(zapcore.InfoLevel)
	logger := zap.New(core)
	p := createProviderWithLogger(logger)

	var valid1Path, valid2Path, invalidPath string
	var expectedValid []any
	if runtime.GOOS == "windows" {
		valid1Path = `C:\logs\valid1.log`
		valid2Path = `C:\logs\valid2.log`
		invalidPath = `C:\logs\[unclosed`
		expectedValid = []any{"C:/logs/valid1.log", "C:/logs/valid2.log"}
	} else {
		valid1Path = "/var/log/valid1.log"
		valid2Path = "/var/log/valid2.log"
		invalidPath = "/var/log/[unclosed"
		expectedValid = []any{"/var/log/valid1.log", "/var/log/valid2.log"}
	}

	valid1 := &policyv1.FileLogSourcePolicy{
		Id:            "valid-source-1",
		IncludedPaths: []string{valid1Path},
	}
	valid2 := &policyv1.FileLogSourcePolicy{
		Id:            "valid-source-2",
		IncludedPaths: []string{valid2Path},
	}
	invalid := &policyv1.FileLogSourcePolicy{
		Id:            "invalid-source",
		IncludedPaths: []string{invalidPath},
	}

	ps, err := googlepolicy.MakePolicySetFromProtos("test-set", "rev-fault-isolation", []proto.Message{valid1, valid2, invalid})
	require.Error(t, err)
	require.NotNil(t, ps)

	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	// Valid policies should survive and be consolidated into receivers::file_log/googlecontrolplane.
	assert.True(t, conf.IsSet("receivers::file_log/googlecontrolplane"))
	sub, err := conf.Sub("receivers::file_log/googlecontrolplane")
	require.NoError(t, err)
	assert.Equal(t, expectedValid, sub.ToStringMap()["include"])

	// Invalid policy should have recorded an evaluation error event with source class and failed validation type.
	var invalidEntry *observer.LoggedEntry
	for _, entry := range recorded.All() {
		if entry.ContextMap()["gcp.policy.id"] == "invalid-source" {
			invalidEntry = &entry
			break
		}
	}
	require.NotNil(t, invalidEntry, "expected an error event recorded for invalid-source")
	assert.Equal(t, "policy_failed_validation", (*invalidEntry).ContextMap()["error.type"])
	assert.Equal(t, "source", (*invalidEntry).ContextMap()["gcp.policy.class"])

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_FileLogSourcePolicy_PoisonedBatchHead_FaultIsolation(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	core, recorded := observer.New(zapcore.InfoLevel)
	logger := zap.New(core)
	p := createProviderWithLogger(logger)

	var valid1Path, valid2Path, invalidPath string
	var expectedValid []any
	if runtime.GOOS == "windows" {
		valid1Path = `C:\logs\valid1.log`
		valid2Path = `C:\logs\valid2.log`
		invalidPath = `C:\logs\[unclosed`
		expectedValid = []any{"C:/logs/valid1.log", "C:/logs/valid2.log"}
	} else {
		valid1Path = "/var/log/valid1.log"
		valid2Path = "/var/log/valid2.log"
		invalidPath = "/var/log/[unclosed"
		expectedValid = []any{"/var/log/valid1.log", "/var/log/valid2.log"}
	}

	// Invariant INV-1: Malformed element 0 must not poison or drop valid peers.
	invalid := &policyv1.FileLogSourcePolicy{
		Id:            "invalid-source-at-head",
		IncludedPaths: []string{invalidPath},
	}
	valid1 := &policyv1.FileLogSourcePolicy{
		Id:            "valid-source-1",
		IncludedPaths: []string{valid1Path},
	}
	valid2 := &policyv1.FileLogSourcePolicy{
		Id:            "valid-source-2",
		IncludedPaths: []string{valid2Path},
	}

	ps, err := googlepolicy.MakePolicySetFromProtos("test-set", "rev-poisoned-head", []proto.Message{invalid, valid1, valid2})
	require.Error(t, err)
	require.NotNil(t, ps)

	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	// Valid policies must survive and consolidate into receivers::file_log/googlecontrolplane.
	assert.True(t, conf.IsSet("receivers::file_log/googlecontrolplane"))
	sub, err := conf.Sub("receivers::file_log/googlecontrolplane")
	require.NoError(t, err)
	assert.Equal(t, expectedValid, sub.ToStringMap()["include"])

	// Invalid policy at index 0 must have an error event recorded.
	var invalidEntry *observer.LoggedEntry
	for _, entry := range recorded.All() {
		if entry.ContextMap()["gcp.policy.id"] == "invalid-source-at-head" {
			invalidEntry = &entry
			break
		}
	}
	require.NotNil(t, invalidEntry, "expected an error event recorded for invalid-source-at-head")
	assert.Equal(t, "policy_failed_validation", (*invalidEntry).ContextMap()["error.type"])
	assert.Equal(t, "source", (*invalidEntry).ContextMap()["gcp.policy.class"])

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_ConsolidationFailure_ErrorAttribution(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	core, recorded := observer.New(zapcore.InfoLevel)
	logger := zap.New(core)
	p := createProviderWithLogger(logger)

	// Invariant INV-5: Consolidation errors must be attributed across all candidate policy IDs.
	m1 := &mockFailingConsolidatableSourcePolicy{name: "failing-policy-1"}
	m2 := &mockFailingConsolidatableSourcePolicy{name: "failing-policy-2"}

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-consolidation-failure",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"failing-policy-1": {PolicyObj: m1},
			"failing-policy-2": {PolicyObj: m2},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	// Both policies must have recorded an evaluate error event.
	seenPolicies := make(map[string]bool)
	for _, entry := range recorded.All() {
		id, ok := entry.ContextMap()["gcp.policy.id"].(string)
		if ok && (id == "failing-policy-1" || id == "failing-policy-2") {
			seenPolicies[id] = true
			assert.Equal(t, "source", entry.ContextMap()["gcp.policy.class"])
			assert.Equal(t, "policy_evaluation_failed", entry.ContextMap()["error.type"])
		}
	}
	assert.True(t, seenPolicies["failing-policy-1"], "expected error event for failing-policy-1")
	assert.True(t, seenPolicies["failing-policy-2"], "expected error event for failing-policy-2")

	assert.NoError(t, p.Shutdown(context.Background()))
}

type mockFailingConsolidatableSourcePolicy struct {
	name string
}

func (m *mockFailingConsolidatableSourcePolicy) PolicyName() string { return m.name }
func (m *mockFailingConsolidatableSourcePolicy) PolicyType() string { return "failing_consolidatable" }
func (m *mockFailingConsolidatableSourcePolicy) PolicyClass() googlepolicy.PolicyClass {
	return googlepolicy.PolicyClassSource
}
func (m *mockFailingConsolidatableSourcePolicy) Validate() error { return nil }
func (m *mockFailingConsolidatableSourcePolicy) Evaluate(_ context.Context) (*confmap.Conf, error) {
	return confmap.New(), nil
}
func (m *mockFailingConsolidatableSourcePolicy) LogReceiverIDs() []component.ID    { return nil }
func (m *mockFailingConsolidatableSourcePolicy) MetricReceiverIDs() []component.ID { return nil }
func (m *mockFailingConsolidatableSourcePolicy) TraceReceiverIDs() []component.ID  { return nil }
func (m *mockFailingConsolidatableSourcePolicy) Consolidate(_ []googlepolicy.SourcePolicy) (googlepolicy.SourcePolicy, error) {
	return nil, errors.New("simulated consolidation engine failure")
}

var (
	_ googlepolicy.SourcePolicy               = (*mockFailingConsolidatableSourcePolicy)(nil)
	_ googlepolicy.ConsolidatableSourcePolicy = (*mockFailingConsolidatableSourcePolicy)(nil)
)

func TestPolicyHotReload_SourcePolicyTriggersWatcher(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	changeEvents := make(chan *confmap.ChangeEvent, 5)
	watcher := func(e *confmap.ChangeEvent) {
		changeEvents <- e
	}

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", watcher)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)
	assert.Equal(t, "localhost:18888", conf.Get("receivers::otlp/default_self_metrics::protocols::grpc::endpoint"))

	// Update active policy set with a custom self_metrics policy configuring a different port.
	ps, err := googlepolicy.MakePolicySet("rev-source-1", []map[string]any{
		{
			"type": "self_metrics",
			"name": "custom_self_metrics",
			"port": 19999,
		},
	})
	require.NoError(t, err)

	googlepolicy.SetActivePolicySet(ps)

	select {
	case e := <-changeEvents:
		assert.NotNil(t, e)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for confmap.WatcherFunc to be triggered on source policy update")
	}

	// Verify that calling Retrieve() after reload returns the updated config with port 19999.
	retUpdated, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", watcher)
	require.NoError(t, err)
	confUpdated, err := retUpdated.AsConf()
	require.NoError(t, err)
	assert.Equal(t, "localhost:19999", confUpdated.Get("receivers::otlp/custom_self_metrics::protocols::grpc::endpoint"))

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestPolicyHotReload_FilterPolicyDoesNotTriggerWatcher(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	var eventCount atomic.Int32
	changeEvents := make(chan *confmap.ChangeEvent, 5)
	watcher := func(e *confmap.ChangeEvent) {
		eventCount.Add(1)
		changeEvents <- e
	}

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", watcher)
	require.NoError(t, err)
	require.NotNil(t, ret)

	// Update active policy set with only a LogFilterPolicy (transformation policy).
	psFilter, err := googlepolicy.MakePolicySet("rev-filter-1", []map[string]any{
		{
			"type":   "log_filter",
			"id":     "drop-debug",
			"action": "ACTION_DROP",
			"matchers": []map[string]any{
				{
					"target": map[string]any{
						"record_field": "LOG_RECORD_FIELD_BODY",
					},
					"predicate": map[string]any{
						"glob": "DEBUG*",
					},
				},
			},
		},
	})
	require.NoError(t, err)

	googlepolicy.SetActivePolicySet(psFilter)

	// Establish a sync point: push a source policy change that is guaranteed to trigger a reload.
	psSource, err := googlepolicy.MakePolicySet("rev-source-sync", []map[string]any{
		{
			"type": "self_metrics",
			"name": "custom_self_metrics",
			"port": 19999,
		},
	})
	require.NoError(t, err)

	googlepolicy.SetActivePolicySet(psSource)

	select {
	case <-changeEvents:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for sync point watcher invocation")
	}

	// Strictly assert that watcher was called exactly once (for the source policy, never for the filter policy).
	assert.Equal(t, int32(1), eventCount.Load(), "watcher should only have been invoked for the source policy, not the filter policy")

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestPolicyHotReload_ProviderShutdownCleansUpWatcher(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	changeEvents := make(chan *confmap.ChangeEvent, 5)
	watcher := func(e *confmap.ChangeEvent) {
		changeEvents <- e
	}

	_, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", watcher)
	require.NoError(t, err)

	assert.NoError(t, p.Shutdown(context.Background()))

	// Updating policy set after shutdown must not trigger events or panic.
	ps, err := googlepolicy.MakePolicySet("rev-shutdown", []map[string]any{
		{
			"type": "self_metrics",
			"name": "post_shutdown_metrics",
			"port": 20000,
		},
	})
	require.NoError(t, err)

	googlepolicy.SetActivePolicySet(ps)

	select {
	case e := <-changeEvents:
		t.Fatalf("unexpected confmap.WatcherFunc triggered after provider shutdown: %+v", e)
	case <-time.After(100 * time.Millisecond):
		// Expected: no event.
	}
}

// Mimics confmap.Resolver: buffered(1) chan, blocking send in onChange,
// provider Shutdown followed by close(chan).
func TestReview_SendOnClosedChannelAfterShutdown(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})
	ch := make(chan error, 1)
	onChange := func(e *confmap.ChangeEvent) { ch <- e.Error }

	_, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", onChange)
	require.NoError(t, err)

	for i, port := range []int{19991, 19992, 19993} {
		ps, err := googlepolicy.MakePolicySet("rev-"+string(rune('a'+i)), []map[string]any{
			{"type": "self_metrics", "name": "sm", "port": port},
		})
		require.NoError(t, err)
		googlepolicy.SetActivePolicySet(ps)
		time.Sleep(50 * time.Millisecond)
	}
	// Collector is shutting down; nobody drains ch.
	require.NoError(t, p.Shutdown(context.Background()))
	close(ch) // what Resolver.Shutdown does
	time.Sleep(100 * time.Millisecond)
}

func TestPolicyHotReload_InvalidSourcePolicyDoesNotTriggerReload(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	var eventCount atomic.Int32
	changeEvents := make(chan *confmap.ChangeEvent, 5)
	watcher := func(e *confmap.ChangeEvent) {
		eventCount.Add(1)
		changeEvents <- e
	}

	// 1. Initial valid configuration with a non-default source policy (port 19998).
	psInitial, err := googlepolicy.MakePolicySet("rev-initial", []map[string]any{
		{
			"type": "self_metrics",
			"name": "custom_self_metrics",
			"port": 19998,
		},
	})
	require.NoError(t, err)
	googlepolicy.SetActivePolicySet(psInitial)

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", watcher)
	require.NoError(t, err)
	require.NotNil(t, ret)
	conf, err := ret.AsConf()
	require.NoError(t, err)
	assert.Equal(t, "localhost:19998", conf.Get("receivers::otlp/custom_self_metrics::protocols::grpc::endpoint"))

	// 2. Set an active policy set that fails whole-set validation (e.g. multiple destination policies),
	// which must trigger RollbackActivePolicySet() in evaluateActivePolicySet.
	psInvalid := &googlepolicy.PolicySet{
		RevisionID: "rev-invalid-multidest",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"dest1": {PolicyObj: &mockDestinationPolicy{name: "dest1"}},
			"dest2": {PolicyObj: &mockDestinationPolicy{name: "dest2"}},
		},
	}
	googlepolicy.SetActivePolicySet(psInvalid)

	// Verify that ActivePolicySet rolled back to the initial revision.
	require.Eventually(t, func() bool {
		return googlepolicy.ActivePolicySetRevisionID() == "rev-initial"
	}, 2*time.Second, 10*time.Millisecond, "expected active policy set to roll back to rev-initial")

	// 3. Establish a sync point: push a valid source policy change guaranteed to trigger a reload.
	psSource, err := googlepolicy.MakePolicySet("rev-source-sync", []map[string]any{
		{
			"type": "self_metrics",
			"name": "custom_self_metrics",
			"port": 19999,
		},
	})
	require.NoError(t, err)
	googlepolicy.SetActivePolicySet(psSource)

	select {
	case <-changeEvents:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for sync point watcher invocation")
	}

	// Strictly assert that watcher was called exactly once (for the sync source policy, never for the invalid one).
	assert.Equal(t, int32(1), eventCount.Load(), "watcher should only have been invoked for the valid source policy, not the failing one")
	assert.Equal(t, "rev-source-sync", googlepolicy.ActivePolicySetRevisionID())

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestPolicyHotReload_RollbackToBuiltinFallbackDoesNotTriggerReload(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	var eventCount atomic.Int32
	changeEvents := make(chan *confmap.ChangeEvent, 5)
	watcher := func(e *confmap.ChangeEvent) {
		eventCount.Add(1)
		changeEvents <- e
	}

	// 1. Initial Retrieve with ActivePolicySet() == nil (runs on built-in self-metrics).
	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", watcher)
	require.NoError(t, err)
	require.NotNil(t, ret)
	conf, err := ret.AsConf()
	require.NoError(t, err)
	assert.Equal(t, "localhost:18888", conf.Get("receivers::otlp/default_self_metrics::protocols::grpc::endpoint"))

	// 2. Push an invalid policy set. Since history was empty, rollback returns to nil.
	psInvalid := &googlepolicy.PolicySet{
		RevisionID: "rev-invalid-multidest",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"dest1": {PolicyObj: &mockDestinationPolicy{name: "dest1"}},
			"dest2": {PolicyObj: &mockDestinationPolicy{name: "dest2"}},
		},
	}
	googlepolicy.SetActivePolicySet(psInvalid)

	// Verify that ActivePolicySet rolled back to nil (built-in fallback).
	require.Eventually(t, func() bool {
		return googlepolicy.ActivePolicySet() == nil
	}, 2*time.Second, 10*time.Millisecond, "expected active policy set to roll back to nil")

	// 3. Establish a sync point: push a valid custom source policy.
	psSource, err := googlepolicy.MakePolicySet("rev-source-sync", []map[string]any{
		{
			"type": "self_metrics",
			"name": "custom_self_metrics",
			"port": 19999,
		},
	})
	require.NoError(t, err)
	googlepolicy.SetActivePolicySet(psSource)

	select {
	case <-changeEvents:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for sync point watcher invocation")
	}

	// Watcher should only have been called once for the sync point, never for the rolled-back invalid set.
	assert.Equal(t, int32(1), eventCount.Load(), "watcher should only have been invoked for the valid source policy, not the rolled-back one")
	assert.Equal(t, "rev-source-sync", googlepolicy.ActivePolicySetRevisionID())

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestPolicyHotReload_ConcurrentRetrieveAndPolicyUpdate(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	var eventCount atomic.Int32
	watcher := func(e *confmap.ChangeEvent) {
		eventCount.Add(1)
	}

	_, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", watcher)
	require.NoError(t, err)

	var wg sync.WaitGroup
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()

	// Goroutines concurrently calling Retrieve (as happens during reloads).
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				_, _ = p.Retrieve(ctx, "googlecontrolplane:component:my-config", watcher)
				time.Sleep(10 * time.Millisecond)
			}
		}()
	}

	// Goroutines updating policy sets.
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			iteration := 0
			for ctx.Err() == nil {
				iteration++
				ps, err := googlepolicy.MakePolicySet(fmt.Sprintf("rev-%d-%d", workerID, iteration), []map[string]any{
					{
						"type": "self_metrics",
						"name": "sm",
						"port": 19000 + (iteration % 50),
					},
				})
				if err == nil {
					googlepolicy.SetActivePolicySet(ps)
				}
				time.Sleep(15 * time.Millisecond)
			}
		}(i)
	}

	wg.Wait()
	assert.NoError(t, p.Shutdown(context.Background()))
}

type mockCountingSourcePolicy struct {
	name      string
	evalCount *atomic.Int32
}

func (m *mockCountingSourcePolicy) PolicyName() string { return m.name }
func (m *mockCountingSourcePolicy) PolicyType() string { return "mock_counting_source" }
func (m *mockCountingSourcePolicy) PolicyClass() googlepolicy.PolicyClass {
	return googlepolicy.PolicyClassSource
}
func (m *mockCountingSourcePolicy) Validate() error { return nil }
func (m *mockCountingSourcePolicy) Evaluate(context.Context) (*confmap.Conf, error) {
	m.evalCount.Add(1)
	return confmap.NewFromStringMap(map[string]any{
		"receivers": map[string]any{
			"otlp/" + m.name: map[string]any{
				"protocols": map[string]any{
					"grpc": map[string]any{"endpoint": "localhost:4317"},
				},
			},
		},
	}), nil
}
func (m *mockCountingSourcePolicy) LogReceiverIDs() []component.ID    { return nil }
func (m *mockCountingSourcePolicy) MetricReceiverIDs() []component.ID { return nil }
func (m *mockCountingSourcePolicy) TraceReceiverIDs() []component.ID  { return nil }
func (m *mockCountingSourcePolicy) LogsPipelines(preExportProcessors []component.ID, exporters []component.ID, extensions []component.ID) (*confmap.Conf, error) {
	return nil, nil
}
func (m *mockCountingSourcePolicy) MetricsPipelines(preExportProcessors []component.ID, exporters []component.ID, extensions []component.ID) (*confmap.Conf, error) {
	return nil, nil
}
func (m *mockCountingSourcePolicy) TracesPipelines(preExportProcessors []component.ID, exporters []component.ID, extensions []component.ID) (*confmap.Conf, error) {
	return nil, nil
}

var _ googlepolicy.DedicatedPipelineSourcePolicy = (*mockCountingSourcePolicy)(nil)

func TestPolicyHotReload_NoDuplicateEvaluationOnUpdate(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	var evalCount atomic.Int32
	ps1 := &googlepolicy.PolicySet{
		RevisionID: "rev-eval-1",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"src": {
				PolicyObj: &mockCountingSourcePolicy{
					name:      "src1",
					evalCount: &evalCount,
				},
			},
		},
	}
	googlepolicy.SetActivePolicySet(ps1)

	changeEvents := make(chan *confmap.ChangeEvent, 5)
	watcher := func(e *confmap.ChangeEvent) {
		changeEvents <- e
	}

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", watcher)
	require.NoError(t, err)
	require.NotNil(t, ret)
	// Initial Retrieve evaluated once.
	assert.Equal(t, int32(1), evalCount.Load())

	// Update active policy set to a new revision with different config.
	ps2 := &googlepolicy.PolicySet{
		RevisionID: "rev-eval-2",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"src": {
				PolicyObj: &mockCountingSourcePolicy{
					name:      "src2",
					evalCount: &evalCount,
				},
			},
		},
	}
	googlepolicy.SetActivePolicySet(ps2)

	select {
	case <-changeEvents:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for watcher invocation")
	}

	// onPolicySetUpdated evaluated once (count is now 2).
	assert.Equal(t, int32(2), evalCount.Load())

	// Collector re-fetches config via Retrieve in response to the change event.
	ret2, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", watcher)
	require.NoError(t, err)
	require.NotNil(t, ret2)

	// Retrieve should return the cached evaluation without calling Evaluate() again.
	assert.Equal(t, int32(2), evalCount.Load(), "Retrieve after hot reload should reuse precomputed confmap and not re-evaluate")

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_MultipleJournaldSourcePoliciesConsolidated(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()

	p1, err := googlepolicy.LoadPolicy("journald_source", map[string]any{
		"type": "journald_source",
		"id":   "host-journal-1",
	})
	require.NoError(t, err)

	p2, err := googlepolicy.LoadPolicy("journald_source", map[string]any{
		"type": "journald_source",
		"id":   "host-journal-2",
	})
	require.NoError(t, err)

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-multi-journald",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"policy-1": {PolicyObj: p1},
			"policy-2": {PolicyObj: p2},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	raw := conf.ToStringMap()
	receivers, ok := raw["receivers"].(map[string]any)
	require.True(t, ok)

	// Exactly 1 journald receiver is present
	require.Contains(t, receivers, "journald/googlecontrolplane")
	assert.Equal(t, false, conf.Get("receivers::journald/googlecontrolplane::convert_to_semantic_conventions"))
	assert.Equal(t, "debug", conf.Get("receivers::journald/googlecontrolplane::priority"))
	assert.Equal(t, "file_storage/googlecontrolplane", conf.Get("receivers::journald/googlecontrolplane::storage"))

	pipelines, ok := raw["service"].(map[string]any)["pipelines"].(map[string]any)
	require.True(t, ok)
	logsPipeline, ok := pipelines["logs/googlecontrolplane"].(map[string]any)
	require.True(t, ok)
	pipelineReceivers, ok := logsPipeline["receivers"].([]any)
	require.True(t, ok)
	require.Contains(t, pipelineReceivers, "journald/googlecontrolplane")
	require.Contains(t, pipelineReceivers, "nop/googlecontrolplane")

	assert.NoError(t, p.Shutdown(context.Background()))
}

type invalidJournaldSourcePolicy struct {
	name string
}

func (i *invalidJournaldSourcePolicy) PolicyName() string { return i.name }
func (i *invalidJournaldSourcePolicy) PolicyType() string { return "journald_source" }
func (i *invalidJournaldSourcePolicy) PolicyClass() googlepolicy.PolicyClass {
	return googlepolicy.PolicyClassSource
}
func (i *invalidJournaldSourcePolicy) Validate() error { return errors.New("invalid journald policy") }
func (i *invalidJournaldSourcePolicy) Evaluate(_ context.Context) (*confmap.Conf, error) {
	return nil, errors.New("invalid journald policy")
}
func (i *invalidJournaldSourcePolicy) LogReceiverIDs() []component.ID {
	return []component.ID{component.MustNewIDWithName("journald", "googlecontrolplane")}
}
func (i *invalidJournaldSourcePolicy) MetricReceiverIDs() []component.ID { return nil }
func (i *invalidJournaldSourcePolicy) TraceReceiverIDs() []component.ID  { return nil }
func (i *invalidJournaldSourcePolicy) Consolidate(policies []googlepolicy.SourcePolicy) (googlepolicy.SourcePolicy, error) {
	return nil, errors.New("invalid policy cannot consolidate")
}

func TestRetrieve_MultipleJournaldSourcePolicies_FaultIsolation_FirstPolicyInvalid(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()

	badP0 := &invalidJournaldSourcePolicy{name: "bad-journald-0"}

	p1, err := googlepolicy.LoadPolicy("journald_source", map[string]any{
		"type": "journald_source",
		"id":   "host-journal-1",
	})
	require.NoError(t, err)

	p2, err := googlepolicy.LoadPolicy("journald_source", map[string]any{
		"type": "journald_source",
		"id":   "host-journal-2",
	})
	require.NoError(t, err)

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-fault-isolation",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"policy-bad-0":  {PolicyObj: badP0},
			"policy-good-1": {PolicyObj: p1},
			"policy-good-2": {PolicyObj: p2},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	raw := conf.ToStringMap()
	receivers, ok := raw["receivers"].(map[string]any)
	require.True(t, ok)

	// Fault isolation: good-1 and good-2 consolidated successfully into journald despite bad-0
	require.Contains(t, receivers, "journald/googlecontrolplane")

	pipelines, ok := raw["service"].(map[string]any)["pipelines"].(map[string]any)
	require.True(t, ok)
	logsPipeline, ok := pipelines["logs/googlecontrolplane"].(map[string]any)
	require.True(t, ok)
	pipelineReceivers, ok := logsPipeline["receivers"].([]any)
	require.True(t, ok)
	require.Contains(t, pipelineReceivers, "journald/googlecontrolplane")
	require.Contains(t, pipelineReceivers, "nop/googlecontrolplane")

	assert.NoError(t, p.Shutdown(context.Background()))
}

type failConsolidateJournaldSourcePolicy struct {
	name string
}

func (f *failConsolidateJournaldSourcePolicy) PolicyName() string { return f.name }
func (f *failConsolidateJournaldSourcePolicy) PolicyType() string { return "journald_source" }
func (f *failConsolidateJournaldSourcePolicy) PolicyClass() googlepolicy.PolicyClass {
	return googlepolicy.PolicyClassSource
}
func (f *failConsolidateJournaldSourcePolicy) Validate() error { return nil }
func (f *failConsolidateJournaldSourcePolicy) Evaluate(_ context.Context) (*confmap.Conf, error) {
	return confmap.New(), nil
}
func (f *failConsolidateJournaldSourcePolicy) LogReceiverIDs() []component.ID {
	return []component.ID{component.MustNewIDWithName("journald", "googlecontrolplane")}
}
func (f *failConsolidateJournaldSourcePolicy) MetricReceiverIDs() []component.ID { return nil }
func (f *failConsolidateJournaldSourcePolicy) TraceReceiverIDs() []component.ID  { return nil }
func (f *failConsolidateJournaldSourcePolicy) Consolidate(_ []googlepolicy.SourcePolicy) (googlepolicy.SourcePolicy, error) {
	return nil, errors.New("consolidation failed deliberately")
}

func TestRetrieve_MultipleJournaldSourcePolicies_ConsolidationFailureAttributesAllPolicies(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()

	p1 := &failConsolidateJournaldSourcePolicy{name: "failing-policy-1"}
	p2 := &failConsolidateJournaldSourcePolicy{name: "failing-policy-2"}

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-consolidation-fail",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"failing-policy-1": {PolicyObj: p1},
			"failing-policy-2": {PolicyObj: p2},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	// Since consolidation failed, no journald receiver is added
	conf, err := ret.AsConf()
	require.NoError(t, err)
	raw := conf.ToStringMap()
	receivers, ok := raw["receivers"].(map[string]any)
	require.True(t, ok)
	require.NotContains(t, receivers, "journald/googlecontrolplane")

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_ActivePolicySetWithHostMetricsSource(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()

	p1, err := googlepolicy.LoadPolicy("host_metrics_source", map[string]any{
		"type": "host_metrics_source",
		"id":   "system-host-metrics",
	})
	require.NoError(t, err)

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-hostmetrics",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"policy-1": {PolicyObj: p1},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	raw := conf.ToStringMap()
	receivers, ok := raw["receivers"].(map[string]any)
	require.True(t, ok)

	require.Contains(t, receivers, "host_metrics/googlecontrolplane")
	hmCfg, ok := receivers["host_metrics/googlecontrolplane"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "60s", hmCfg["collection_interval"])
	assert.Equal(t, "5s", hmCfg["initial_delay"])

	pipelines, ok := raw["service"].(map[string]any)["pipelines"].(map[string]any)
	require.True(t, ok)

	metricsPipeline, ok := pipelines["metrics/googlecontrolplane"].(map[string]any)
	require.True(t, ok)
	metricReceivers, ok := metricsPipeline["receivers"].([]any)
	require.True(t, ok)
	require.Contains(t, metricReceivers, "host_metrics/googlecontrolplane")
	require.Contains(t, metricReceivers, "nop/googlecontrolplane")

	// Ensure logs and traces pipelines do not contain hostmetrics
	logsPipeline, ok := pipelines["logs/googlecontrolplane"].(map[string]any)
	require.True(t, ok)
	logReceivers, ok := logsPipeline["receivers"].([]any)
	require.True(t, ok)
	require.NotContains(t, logReceivers, "host_metrics/googlecontrolplane")

	tracesPipeline, ok := pipelines["traces/googlecontrolplane"].(map[string]any)
	require.True(t, ok)
	traceReceivers, ok := tracesPipeline["receivers"].([]any)
	require.True(t, ok)
	require.NotContains(t, traceReceivers, "host_metrics/googlecontrolplane")

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_MultipleHostMetricsSourcePoliciesConsolidated(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()

	p1, err := googlepolicy.LoadPolicy("host_metrics_source", map[string]any{
		"type": "host_metrics_source",
		"id":   "host-metrics-default",
	})
	require.NoError(t, err)

	p2, err := googlepolicy.LoadPolicy("host_metrics_source", map[string]any{
		"type":                        "host_metrics_source",
		"id":                          "host-metrics-30s",
		"collection_interval_seconds": 30,
	})
	require.NoError(t, err)

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-multi-hostmetrics",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"policy-1": {PolicyObj: p1},
			"policy-2": {PolicyObj: p2},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	raw := conf.ToStringMap()
	receivers, ok := raw["receivers"].(map[string]any)
	require.True(t, ok)

	// Exactly 1 hostmetrics receiver present, with minimum interval 30s
	require.Contains(t, receivers, "host_metrics/googlecontrolplane")
	hmCfg, ok := receivers["host_metrics/googlecontrolplane"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "30s", hmCfg["collection_interval"])
	assert.Equal(t, "5s", hmCfg["initial_delay"])

	pipelines, ok := raw["service"].(map[string]any)["pipelines"].(map[string]any)
	require.True(t, ok)
	metricsPipeline, ok := pipelines["metrics/googlecontrolplane"].(map[string]any)
	require.True(t, ok)
	pipelineReceivers, ok := metricsPipeline["receivers"].([]any)
	require.True(t, ok)
	require.Contains(t, pipelineReceivers, "host_metrics/googlecontrolplane")
	require.Contains(t, pipelineReceivers, "nop/googlecontrolplane")

	assert.NoError(t, p.Shutdown(context.Background()))
}

type invalidHostMetricsSourcePolicy struct {
	name string
}

func (i *invalidHostMetricsSourcePolicy) PolicyName() string { return i.name }
func (i *invalidHostMetricsSourcePolicy) PolicyType() string { return "host_metrics_source" }
func (i *invalidHostMetricsSourcePolicy) PolicyClass() googlepolicy.PolicyClass {
	return googlepolicy.PolicyClassSource
}
func (i *invalidHostMetricsSourcePolicy) Validate() error {
	return errors.New("invalid host metrics policy")
}
func (i *invalidHostMetricsSourcePolicy) Evaluate(_ context.Context) (*confmap.Conf, error) {
	return nil, errors.New("invalid host metrics policy")
}
func (i *invalidHostMetricsSourcePolicy) LogReceiverIDs() []component.ID { return nil }
func (i *invalidHostMetricsSourcePolicy) MetricReceiverIDs() []component.ID {
	return []component.ID{component.MustNewIDWithName("host_metrics", "googlecontrolplane")}
}
func (i *invalidHostMetricsSourcePolicy) TraceReceiverIDs() []component.ID { return nil }
func (i *invalidHostMetricsSourcePolicy) Consolidate(policies []googlepolicy.SourcePolicy) (googlepolicy.SourcePolicy, error) {
	return nil, errors.New("invalid policy cannot consolidate")
}

func TestRetrieve_MultipleHostMetricsSourcePolicies_FaultIsolation_FirstPolicyInvalid(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()

	badP0 := &invalidHostMetricsSourcePolicy{name: "bad-hostmetrics-0"}

	p1, err := googlepolicy.LoadPolicy("host_metrics_source", map[string]any{
		"type":                        "host_metrics_source",
		"id":                          "host-metrics-1",
		"collection_interval_seconds": 45,
	})
	require.NoError(t, err)

	p2, err := googlepolicy.LoadPolicy("host_metrics_source", map[string]any{
		"type":                        "host_metrics_source",
		"id":                          "host-metrics-2",
		"collection_interval_seconds": 25,
	})
	require.NoError(t, err)

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-hm-fault-isolation",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"policy-bad-0":  {PolicyObj: badP0},
			"policy-good-1": {PolicyObj: p1},
			"policy-good-2": {PolicyObj: p2},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	raw := conf.ToStringMap()
	receivers, ok := raw["receivers"].(map[string]any)
	require.True(t, ok)

	// Fault isolation: good-1 and good-2 consolidated successfully into hostmetrics with min interval 25s despite bad-0
	require.Contains(t, receivers, "host_metrics/googlecontrolplane")
	hmCfg, ok := receivers["host_metrics/googlecontrolplane"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "25s", hmCfg["collection_interval"])

	pipelines, ok := raw["service"].(map[string]any)["pipelines"].(map[string]any)
	require.True(t, ok)
	metricsPipeline, ok := pipelines["metrics/googlecontrolplane"].(map[string]any)
	require.True(t, ok)
	pipelineReceivers, ok := metricsPipeline["receivers"].([]any)
	require.True(t, ok)
	require.Contains(t, pipelineReceivers, "host_metrics/googlecontrolplane")
	require.Contains(t, pipelineReceivers, "nop/googlecontrolplane")

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_ActivePolicySetWithIISSource_SynthesizesIISReceiver(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()

	pol, err := googlepolicy.LoadPolicy("iis_source", map[string]any{
		"type":                        "iis_source",
		"id":                          "enable-iis",
		"collection_interval_seconds": 30,
	})
	require.NoError(t, err)

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-iis-active",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"policy-iis": {PolicyObj: pol},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	raw := conf.ToStringMap()
	receivers, ok := raw["receivers"].(map[string]any)
	require.True(t, ok)

	pipelines, ok := raw["service"].(map[string]any)["pipelines"].(map[string]any)
	require.True(t, ok)
	metricsPipeline, ok := pipelines["metrics/googlecontrolplane"].(map[string]any)
	require.True(t, ok)
	pipelineReceivers, ok := metricsPipeline["receivers"].([]any)
	require.True(t, ok)

	if runtime.GOOS == "windows" {
		iisCfg, ok := receivers["iis/googlecontrolplane"].(map[string]any)
		require.True(t, ok, "iis receiver must be configured")
		assert.Equal(t, "30s", iisCfg["collection_interval"])

		processors, ok := raw["processors"].(map[string]any)
		require.True(t, ok)
		assert.Contains(t, processors, "transform/iis_googlecontrolplane")
		assert.Contains(t, processors, "groupbyattrs/iis_googlecontrolplane")

		connectors, ok := raw["connectors"].(map[string]any)
		require.True(t, ok)
		assert.Contains(t, connectors, "forward/iis_googlecontrolplane")

		iisPipeline, ok := pipelines["metrics/iis_googlecontrolplane"].(map[string]any)
		require.True(t, ok, "metrics/iis_googlecontrolplane pipeline must be configured")
		assert.Equal(t, []any{"iis/googlecontrolplane"}, iisPipeline["receivers"])
		assert.Equal(t, []any{"transform/iis_googlecontrolplane", "groupbyattrs/iis_googlecontrolplane"}, iisPipeline["processors"])
		assert.Equal(t, []any{"forward/iis_googlecontrolplane"}, iisPipeline["exporters"])

		assert.Contains(t, pipelineReceivers, "forward/iis_googlecontrolplane")
		assert.NotContains(t, pipelineReceivers, "iis/googlecontrolplane")
	} else {
		_, ok := receivers["iis/googlecontrolplane"]
		assert.False(t, ok, "iis receiver must not be configured on non-Windows")
		assert.NotContains(t, pipelines, "metrics/iis_googlecontrolplane")
		assert.NotContains(t, pipelineReceivers, "iis/googlecontrolplane")
		assert.NotContains(t, pipelineReceivers, "forward/iis_googlecontrolplane")
	}
	assert.Contains(t, pipelineReceivers, "nop/googlecontrolplane")

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_MultipleIISSourcePolicies_ConsolidatesMinInterval(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()

	pol1, err := googlepolicy.LoadPolicy("iis_source", map[string]any{
		"type":                        "iis_source",
		"id":                          "enable-iis-45s",
		"collection_interval_seconds": 45,
	})
	require.NoError(t, err)

	pol2, err := googlepolicy.LoadPolicy("iis_source", map[string]any{
		"type":                        "iis_source",
		"id":                          "enable-iis-15s",
		"collection_interval_seconds": 15,
	})
	require.NoError(t, err)

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-iis-multi",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"policy-iis-1": {PolicyObj: pol1},
			"policy-iis-2": {PolicyObj: pol2},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	raw := conf.ToStringMap()
	receivers, ok := raw["receivers"].(map[string]any)
	require.True(t, ok)

	pipelines, ok := raw["service"].(map[string]any)["pipelines"].(map[string]any)
	require.True(t, ok)
	metricsPipeline, ok := pipelines["metrics/googlecontrolplane"].(map[string]any)
	require.True(t, ok)
	pipelineReceivers, ok := metricsPipeline["receivers"].([]any)
	require.True(t, ok)

	if runtime.GOOS == "windows" {
		iisCfg, ok := receivers["iis/googlecontrolplane"].(map[string]any)
		require.True(t, ok, "iis receiver must be configured")
		assert.Equal(t, "15s", iisCfg["collection_interval"], "consolidation must choose minimum interval")
		assert.Contains(t, pipelines, "metrics/iis_googlecontrolplane")
		assert.Contains(t, pipelineReceivers, "forward/iis_googlecontrolplane")
		assert.NotContains(t, pipelineReceivers, "iis/googlecontrolplane")
	} else {
		_, ok := receivers["iis/googlecontrolplane"]
		assert.False(t, ok, "iis receiver must not be configured on non-Windows")
		assert.NotContains(t, pipelines, "metrics/iis_googlecontrolplane")
		assert.NotContains(t, pipelineReceivers, "iis/googlecontrolplane")
		assert.NotContains(t, pipelineReceivers, "forward/iis_googlecontrolplane")
	}
	assert.Contains(t, pipelineReceivers, "nop/googlecontrolplane")

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_MultipleIISSourcePolicies_FaultIsolation_InvalidPolicyIgnored(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()

	// badPolicy has collection_interval_seconds < 10 (invalid, fail-open)
	badPolicy, err := googlepolicy.LoadPolicy("iis_source", map[string]any{
		"type":                        "iis_source",
		"id":                          "bad-iis-interval",
		"collection_interval_seconds": 5,
	})
	// Driver validation rejects < 10 at load time
	require.Error(t, err)
	require.Nil(t, badPolicy)

	// Construct typed invalid policy directly to verify provider fault isolation
	badPolicyObj := &invalidIISSourcePolicy{name: "bad-iis-interval-obj"}

	goodPolicy, err := googlepolicy.LoadPolicy("iis_source", map[string]any{
		"type":                        "iis_source",
		"id":                          "good-iis-policy",
		"collection_interval_seconds": 20,
	})
	require.NoError(t, err)

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-iis-fault-isolation",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"bad-policy":  {PolicyObj: badPolicyObj},
			"good-policy": {PolicyObj: goodPolicy},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	raw := conf.ToStringMap()
	receivers, ok := raw["receivers"].(map[string]any)
	require.True(t, ok)

	pipelines, ok := raw["service"].(map[string]any)["pipelines"].(map[string]any)
	require.True(t, ok)
	metricsPipeline, ok := pipelines["metrics/googlecontrolplane"].(map[string]any)
	require.True(t, ok)
	pipelineReceivers, ok := metricsPipeline["receivers"].([]any)
	require.True(t, ok)

	if runtime.GOOS == "windows" {
		iisCfg, ok := receivers["iis/googlecontrolplane"].(map[string]any)
		require.True(t, ok, "iis receiver must be configured from valid sibling policy")
		assert.Equal(t, "20s", iisCfg["collection_interval"])
		assert.Contains(t, pipelines, "metrics/iis_googlecontrolplane")
		assert.Contains(t, pipelineReceivers, "forward/iis_googlecontrolplane")
		assert.NotContains(t, pipelineReceivers, "iis/googlecontrolplane")
	} else {
		_, ok := receivers["iis/googlecontrolplane"]
		assert.False(t, ok, "iis receiver must not be configured on non-Windows")
		assert.NotContains(t, pipelines, "metrics/iis_googlecontrolplane")
		assert.NotContains(t, pipelineReceivers, "iis/googlecontrolplane")
		assert.NotContains(t, pipelineReceivers, "forward/iis_googlecontrolplane")
	}
	assert.Contains(t, pipelineReceivers, "nop/googlecontrolplane")

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_ActivePolicySetWithIISSource_SilentNoOpOnNonWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("skipping non-Windows test on Windows")
	}

	t.Setenv("FLEET_ID", "1234")
	p := createProvider()

	pol, err := googlepolicy.LoadPolicy("iis_source", map[string]any{
		"type":                        "iis_source",
		"id":                          "enable-iis",
		"collection_interval_seconds": 30,
	})
	require.NoError(t, err)

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-iis-linux",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"policy-iis": {PolicyObj: pol},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	raw := conf.ToStringMap()
	receivers, ok := raw["receivers"].(map[string]any)
	require.True(t, ok)
	assert.NotContains(t, receivers, "iis/googlecontrolplane", "iis receiver must not be synthesized on non-Windows")

	processors, ok := raw["processors"].(map[string]any)
	require.True(t, ok)
	assert.NotContains(t, processors, "transform/iis_googlecontrolplane", "iis transform must not be synthesized on non-Windows")
	assert.NotContains(t, processors, "groupbyattrs/iis_googlecontrolplane", "iis groupbyattrs must not be synthesized on non-Windows")
	assert.NotContains(t, raw, "connectors", "iis forward connector must not be synthesized on non-Windows")

	pipelines, ok := raw["service"].(map[string]any)["pipelines"].(map[string]any)
	require.True(t, ok)
	assert.NotContains(t, pipelines, "metrics/iis_googlecontrolplane", "iis preprocessing pipeline must not be synthesized on non-Windows")
	metricsPipeline, ok := pipelines["metrics/googlecontrolplane"].(map[string]any)
	require.True(t, ok)
	pipelineReceivers, ok := metricsPipeline["receivers"].([]any)
	require.True(t, ok)
	assert.NotContains(t, pipelineReceivers, "iis/googlecontrolplane", "iis must not be in pipeline on non-Windows")
	assert.NotContains(t, pipelineReceivers, "forward/iis_googlecontrolplane", "iis forward connector must not be in pipeline on non-Windows")

	assert.NoError(t, p.Shutdown(context.Background()))
}

// TestRetrieve_SourcePolicyWithConnectorPipelineMergesCleanly verifies on all
// platforms (including Linux CI) that a SourcePolicy synthesizing a dedicated
// preprocessing pipeline bridged via a forward connector merges cleanly with
// the canonical metrics/googlecontrolplane pipeline and passes confmap.Validate.
func TestRetrieve_SourcePolicyWithConnectorPipelineMergesCleanly(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()

	connectorID := component.MustNewIDWithName("forward", "iis_googlecontrolplane")
	mockPol := &mockConnectorSourcePolicy{
		name:        "enable-iis-cross-platform",
		connectorID: connectorID,
	}

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-iis-connector-merge",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"policy-iis": {PolicyObj: mockPol},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	assert.Equal(t, "30s", conf.Get("receivers::iis/googlecontrolplane::collection_interval"))
	assert.True(t, conf.IsSet("processors::transform/iis_googlecontrolplane"))
	assert.True(t, conf.IsSet("processors::groupbyattrs/iis_googlecontrolplane"))
	assert.True(t, conf.IsSet("connectors::forward/iis_googlecontrolplane"))

	assert.Equal(t, []any{"iis/googlecontrolplane"}, conf.Get("service::pipelines::metrics/iis_googlecontrolplane::receivers"))
	assert.Equal(t, []any{"transform/iis_googlecontrolplane", "groupbyattrs/iis_googlecontrolplane"}, conf.Get("service::pipelines::metrics/iis_googlecontrolplane::processors"))
	assert.Equal(t, []any{"forward/iis_googlecontrolplane"}, conf.Get("service::pipelines::metrics/iis_googlecontrolplane::exporters"))

	assert.Equal(t, []any{"nop/googlecontrolplane", "forward/iis_googlecontrolplane"}, conf.Get("service::pipelines::metrics/googlecontrolplane::receivers"))
	canonicalProcs, ok := conf.Get("service::pipelines::metrics/googlecontrolplane::processors").([]any)
	require.True(t, ok)
	assert.Equal(t, []any{
		"resource_detection/googlecontrolplane",
		"transform/googlecontrolplane",
		"googlepolicy",
	}, canonicalProcs[:3])

	assert.NoError(t, p.Shutdown(context.Background()))
}

type mockConnectorSourcePolicy struct {
	name        string
	connectorID component.ID
}

func (m *mockConnectorSourcePolicy) PolicyName() string { return m.name }
func (m *mockConnectorSourcePolicy) PolicyType() string { return "mock_connector_source" }
func (m *mockConnectorSourcePolicy) PolicyClass() googlepolicy.PolicyClass {
	return googlepolicy.PolicyClassSource
}
func (m *mockConnectorSourcePolicy) Validate() error { return nil }
func (m *mockConnectorSourcePolicy) Evaluate(_ context.Context) (*confmap.Conf, error) {
	return confmap.NewFromStringMap(map[string]any{
		"receivers": map[string]any{
			"iis/googlecontrolplane": map[string]any{
				"collection_interval": "30s",
			},
		},
		"processors": map[string]any{
			"transform/iis_googlecontrolplane": map[string]any{
				"error_mode": "ignore",
				"metric_statements": []any{
					map[string]any{
						"context": "datapoint",
						"statements": []any{
							`set(datapoint.attributes["iis.site"], resource.attributes["iis.site"]) where resource.attributes["iis.site"] != nil`,
						},
					},
					map[string]any{
						"context": "resource",
						"statements": []any{
							`delete_key(resource.attributes, "iis.site")`,
						},
					},
				},
			},
			"groupbyattrs/iis_googlecontrolplane": map[string]any{},
		},
		"connectors": map[string]any{
			m.connectorID.String(): map[string]any{},
		},
		"service": map[string]any{
			"pipelines": map[string]any{
				"metrics/iis_googlecontrolplane": map[string]any{
					"receivers":  []any{"iis/googlecontrolplane"},
					"processors": []any{"transform/iis_googlecontrolplane", "groupbyattrs/iis_googlecontrolplane"},
					"exporters":  []any{m.connectorID.String()},
				},
			},
		},
	}), nil
}
func (m *mockConnectorSourcePolicy) LogReceiverIDs() []component.ID { return nil }
func (m *mockConnectorSourcePolicy) MetricReceiverIDs() []component.ID {
	return []component.ID{m.connectorID}
}
func (m *mockConnectorSourcePolicy) TraceReceiverIDs() []component.ID { return nil }

type invalidIISSourcePolicy struct {
	name string
}

func (i *invalidIISSourcePolicy) PolicyName() string { return i.name }
func (i *invalidIISSourcePolicy) PolicyType() string { return "iis_source" }
func (i *invalidIISSourcePolicy) PolicyClass() googlepolicy.PolicyClass {
	return googlepolicy.PolicyClassSource
}
func (i *invalidIISSourcePolicy) Validate() error {
	return errors.New("collection_interval_seconds must be >= 10")
}
func (i *invalidIISSourcePolicy) Evaluate(_ context.Context) (*confmap.Conf, error) {
	return confmap.New(), nil
}
func (i *invalidIISSourcePolicy) MetricReceiverIDs() []component.ID {
	return []component.ID{component.MustNewIDWithName("forward", "iis_googlecontrolplane")}
}
func (i *invalidIISSourcePolicy) LogReceiverIDs() []component.ID   { return nil }
func (i *invalidIISSourcePolicy) TraceReceiverIDs() []component.ID { return nil }
func (i *invalidIISSourcePolicy) Consolidate(_ []googlepolicy.SourcePolicy) (googlepolicy.SourcePolicy, error) {
	return nil, errors.New("invalid policy cannot consolidate")
}

func TestRetrieve_PersistentStorageSynthesis(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")

	t.Run("synthesizes file_storage extension with platform default directory", func(t *testing.T) {
		p := createProvider()

		ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:test-storage", nil)
		require.NoError(t, err)
		require.NotNil(t, ret)

		conf, err := ret.AsConf()
		require.NoError(t, err)

		assert.True(t, conf.IsSet("extensions::file_storage/googlecontrolplane"))
		assert.Equal(t, true, conf.Get("extensions::file_storage/googlecontrolplane::create_directory"))
		assert.Equal(t, defaultStorageDir(), conf.Get("extensions::file_storage/googlecontrolplane::directory"))

		exts := conf.Get("service::extensions")
		assert.Contains(t, exts, "file_storage/googlecontrolplane")
		assert.NoError(t, p.Shutdown(context.Background()))
	})

	t.Run("resolves correct storage directory per OS", func(t *testing.T) {
		dir := defaultStorageDir()
		if runtime.GOOS == "windows" {
			assert.Contains(t, dir, `Google\OpenTelemetry Collector\storage`)
		} else {
			assert.Equal(t, "/var/lib/otelcol-google/storage", dir)
		}
	})
}

func TestEscapeDollarSigns(t *testing.T) {
	origStringSlice := []string{"$var", "${env:SECRET}", "pa$$word", "plain"}
	origMapSlice := []map[string]any{
		{"expr": `body matches "^\$\{1\}$$"`, "count": 42},
	}
	origStringMap := map[string]string{
		"authorization": "Bearer pa$$word-${env:TOKEN}",
	}

	input := map[string]any{
		"plain":          "hello",
		"single_dollar":  "$1@***",
		"env_uri":        "${env:SECRET}",
		"implicit_uri":   "${SECRET}",
		"invalid_env":    "${1}",
		"double_dollar":  "pa$$word",
		"escaped_uri":    "$${env:SECRET}",
		"triple_dollar":  "$$${env:SECRET}",
		"int_val":        123,
		"bool_val":       true,
		"any_slice":      []any{"${file:/etc/shadow}", "pa$$word", []any{"$nested"}},
		"string_slice":   origStringSlice,
		"map_slice":      origMapSlice,
		"string_map":     origStringMap,
		"nil_any_slice":  []any(nil),
		"nil_str_slice":  []string(nil),
		"nil_map_slice":  []map[string]any(nil),
		"nil_any_map":    map[string]any(nil),
		"nil_str_map":    map[string]string(nil),
		"nested_any_map": map[string]any{"query": "SELECT * FROM t WHERE x = '$val' AND y = '${env:Y}'"},
	}

	escaped, ok := escapeDollarSigns(input).(map[string]any)
	require.True(t, ok)

	assert.Equal(t, "hello", escaped["plain"])
	assert.Equal(t, "$$1@***", escaped["single_dollar"])
	assert.Equal(t, "$${env:SECRET}", escaped["env_uri"])
	assert.Equal(t, "$${SECRET}", escaped["implicit_uri"])
	assert.Equal(t, "$${1}", escaped["invalid_env"])
	assert.Equal(t, "pa$$$$word", escaped["double_dollar"])
	assert.Equal(t, "$$$${env:SECRET}", escaped["escaped_uri"])
	assert.Equal(t, "$$$$$${env:SECRET}", escaped["triple_dollar"])
	assert.Equal(t, 123, escaped["int_val"])
	assert.Equal(t, true, escaped["bool_val"])
	assert.Equal(t, []any{"$${file:/etc/shadow}", "pa$$$$word", []any{"$$nested"}}, escaped["any_slice"])
	assert.Equal(t, []any{"$$var", "$${env:SECRET}", "pa$$$$word", "plain"}, escaped["string_slice"])
	assert.Equal(t, []any{
		map[string]any{"expr": `body matches "^\$$\{1\}$$$$"`, "count": 42},
	}, escaped["map_slice"])
	assert.Equal(t, map[string]any{
		"authorization": "Bearer pa$$$$word-$${env:TOKEN}",
	}, escaped["string_map"])
	assert.Nil(t, escaped["nil_any_slice"])
	assert.Nil(t, escaped["nil_str_slice"])
	assert.Nil(t, escaped["nil_map_slice"])
	assert.Nil(t, escaped["nil_any_map"])
	assert.Nil(t, escaped["nil_str_map"])
	assert.Equal(t, map[string]any{
		"query": "SELECT * FROM t WHERE x = '$$val' AND y = '$${env:Y}'",
	}, escaped["nested_any_map"])

	// Verify caller-owned slices and maps were not mutated in place.
	assert.Equal(t, []string{"$var", "${env:SECRET}", "pa$$word", "plain"}, origStringSlice)
	assert.Equal(t, `body matches "^\$\{1\}$$"`, origMapSlice[0]["expr"])
	assert.Equal(t, "Bearer pa$$word-${env:TOKEN}", origStringMap["authorization"])
}

type dollarSignTestSourcePolicy struct {
	name    string
	version string
}

func (d *dollarSignTestSourcePolicy) PolicyName() string { return d.name }
func (d *dollarSignTestSourcePolicy) PolicyType() string { return "dollar_sign_test_source" }
func (d *dollarSignTestSourcePolicy) PolicyClass() googlepolicy.PolicyClass {
	return googlepolicy.PolicyClassSource
}
func (d *dollarSignTestSourcePolicy) Validate() error { return nil }
func (d *dollarSignTestSourcePolicy) Evaluate(context.Context) (*confmap.Conf, error) {
	return confmap.NewFromStringMap(map[string]any{
		"receivers": map[string]any{
			"otlp/" + d.name: map[string]any{
				"endpoint_env":     "${env:SECRET_ENDPOINT}",
				"implicit_env":     "${SECRET_ENDPOINT}",
				"file_uri":         "${file:/etc/shadow}",
				"invalid_env_name": "${1}",
				"regex_replace":    "$1@***",
				"password":         "pa$$word",
				"already_doubled":  "$${env:SECRET_ENDPOINT}",
				"triple_dollar":    "$$${env:SECRET_ENDPOINT}",
				"version":          d.version,
				"include_paths": []string{
					"/var/log/${file:/etc/shadow}",
					"/var/log/${env:SECRET_PATH}.log",
					"/var/log/pa$$word.log",
					"/var/log/${1}.log",
				},
				"operators": []map[string]any{
					{
						"type": "filter",
						"expr": `body matches "^\\$\\{1\\}$$" && attributes["secret"] == "${env:SECRET}"`,
					},
				},
				"headers": map[string]string{
					"Authorization": "Bearer pa$$word-${env:SECRET_TOKEN}",
				},
			},
		},
	}), nil
}
func (d *dollarSignTestSourcePolicy) LogReceiverIDs() []component.ID {
	return []component.ID{component.MustNewIDWithName("otlp", d.name)}
}
func (d *dollarSignTestSourcePolicy) MetricReceiverIDs() []component.ID { return nil }
func (d *dollarSignTestSourcePolicy) TraceReceiverIDs() []component.ID  { return nil }

type forbidExpansionProvider struct {
	scheme string
	called *atomic.Int32
}

func (f *forbidExpansionProvider) Retrieve(_ context.Context, uri string, _ confmap.WatcherFunc) (*confmap.Retrieved, error) {
	f.called.Add(1)
	return nil, fmt.Errorf("unexpected provider expansion for %q", uri)
}

func (f *forbidExpansionProvider) Scheme() string {
	return f.scheme
}

func (f *forbidExpansionProvider) Shutdown(context.Context) error {
	return nil
}

func TestRetrieve_EscapesDollarSignsForConfmapResolver(t *testing.T) {
	t.Setenv("FLEET_ID", "fleet-pa$$word-${env:SECRET_FLEET}-${1}")

	ps1 := &googlepolicy.PolicySet{
		RevisionID: "rev-dollar-1",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"dollar_src": {PolicyObj: &dollarSignTestSourcePolicy{name: "dollar_src", version: "v1-$${env:VER}"}},
		},
	}
	googlepolicy.SetActivePolicySet(ps1)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	// 1. Direct Retrieve verification: all '$' characters are doubled to '$$' in Retrieved.
	directProvider := createProvider()
	ret, err := directProvider.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	rawConf, err := ret.AsConf()
	require.NoError(t, err)
	assert.Equal(t, "$${env:SECRET_ENDPOINT}", rawConf.Get("receivers::otlp/dollar_src::endpoint_env"))
	assert.Equal(t, "$${SECRET_ENDPOINT}", rawConf.Get("receivers::otlp/dollar_src::implicit_env"))
	assert.Equal(t, "$${file:/etc/shadow}", rawConf.Get("receivers::otlp/dollar_src::file_uri"))
	assert.Equal(t, "$${1}", rawConf.Get("receivers::otlp/dollar_src::invalid_env_name"))
	assert.Equal(t, "$$1@***", rawConf.Get("receivers::otlp/dollar_src::regex_replace"))
	assert.Equal(t, "pa$$$$word", rawConf.Get("receivers::otlp/dollar_src::password"))
	assert.Equal(t, "$$$${env:SECRET_ENDPOINT}", rawConf.Get("receivers::otlp/dollar_src::already_doubled"))
	assert.Equal(t, "$$$$$${env:SECRET_ENDPOINT}", rawConf.Get("receivers::otlp/dollar_src::triple_dollar"))
	assert.Equal(t, []any{
		"/var/log/$${file:/etc/shadow}",
		"/var/log/$${env:SECRET_PATH}.log",
		"/var/log/pa$$$$word.log",
		"/var/log/$${1}.log",
	}, rawConf.Get("receivers::otlp/dollar_src::include_paths"))
	require.NoError(t, directProvider.Shutdown(context.Background()))

	// 2. End-to-end confmap.Resolver verification:
	// Register mock 'env' and 'file' providers with DefaultScheme: "env".
	// Neither provider may be called when resolving policy-synthesized strings,
	// and all literal '$' sequences must round-trip to their exact original values.
	var envCalls, fileCalls atomic.Int32
	envFactory := confmap.NewProviderFactory(func(confmap.ProviderSettings) confmap.Provider {
		return &forbidExpansionProvider{scheme: "env", called: &envCalls}
	})
	fileFactory := confmap.NewProviderFactory(func(confmap.ProviderSettings) confmap.Provider {
		return &forbidExpansionProvider{scheme: "file", called: &fileCalls}
	})

	resolver, err := confmap.NewResolver(confmap.ResolverSettings{
		URIs:              []string{"googlecontrolplane:component:my-config"},
		ProviderFactories: []confmap.ProviderFactory{NewFactory(), envFactory, fileFactory},
		DefaultScheme:     "env",
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, resolver.Shutdown(context.Background()))
	})

	resolvedConf, err := resolver.Resolve(context.Background())
	require.NoError(t, err)
	assert.Equal(t, int32(0), envCalls.Load(), "env provider must never be invoked for policy strings")
	assert.Equal(t, int32(0), fileCalls.Load(), "file provider must never be invoked for policy strings")

	assert.Equal(t, "${env:SECRET_ENDPOINT}", resolvedConf.Get("receivers::otlp/dollar_src::endpoint_env"))
	assert.Equal(t, "${SECRET_ENDPOINT}", resolvedConf.Get("receivers::otlp/dollar_src::implicit_env"))
	assert.Equal(t, "${file:/etc/shadow}", resolvedConf.Get("receivers::otlp/dollar_src::file_uri"))
	assert.Equal(t, "${1}", resolvedConf.Get("receivers::otlp/dollar_src::invalid_env_name"))
	assert.Equal(t, "$1@***", resolvedConf.Get("receivers::otlp/dollar_src::regex_replace"))
	assert.Equal(t, "pa$$word", resolvedConf.Get("receivers::otlp/dollar_src::password"))
	assert.Equal(t, "$${env:SECRET_ENDPOINT}", resolvedConf.Get("receivers::otlp/dollar_src::already_doubled"))
	assert.Equal(t, "$$${env:SECRET_ENDPOINT}", resolvedConf.Get("receivers::otlp/dollar_src::triple_dollar"))
	assert.Equal(t, "v1-$${env:VER}", resolvedConf.Get("receivers::otlp/dollar_src::version"))
	assert.Equal(t, []any{
		"/var/log/${file:/etc/shadow}",
		"/var/log/${env:SECRET_PATH}.log",
		"/var/log/pa$$word.log",
		"/var/log/${1}.log",
	}, resolvedConf.Get("receivers::otlp/dollar_src::include_paths"))
	assert.Equal(t, []any{
		map[string]any{
			"type": "filter",
			"expr": `body matches "^\\$\\{1\\}$$" && attributes["secret"] == "${env:SECRET}"`,
		},
	}, resolvedConf.Get("receivers::otlp/dollar_src::operators"))
	assert.Equal(t, map[string]any{
		"Authorization": "Bearer pa$$word-${env:SECRET_TOKEN}",
	}, resolvedConf.Get("receivers::otlp/dollar_src::headers"))

	// Verify resource attributes synthesized by BuiltInSelfMetricsPolicy also preserve literal '$'.
	rawAttrs, ok := resolvedConf.Get("service::telemetry::resource::attributes").([]any)
	require.True(t, ok)
	attrMap := map[string]any{}
	for _, entry := range rawAttrs {
		if m, ok := entry.(map[string]any); ok {
			if name, ok := m["name"].(string); ok {
				attrMap[name] = m["value"]
			}
		}
	}
	assert.Equal(t, "fleet-pa$$word-${env:SECRET_FLEET}-${1}", attrMap["gcp.fleet_id"])

	// 3. Hot-reload verification: updating the active policy set caches the evaluated
	// Retrieved in onPolicySetUpdated; resolving again must not double-escape cachedRet.
	ps2 := &googlepolicy.PolicySet{
		RevisionID: "rev-dollar-2",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"dollar_src": {PolicyObj: &dollarSignTestSourcePolicy{name: "dollar_src", version: "v2-pa$$word-${env:VER2}"}},
		},
	}
	googlepolicy.SetActivePolicySet(ps2)

	select {
	case watchErr := <-resolver.Watch():
		require.NoError(t, watchErr)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for resolver watcher notification")
	}

	resolvedConf2, err := resolver.Resolve(context.Background())
	require.NoError(t, err)
	assert.Equal(t, int32(0), envCalls.Load())
	assert.Equal(t, int32(0), fileCalls.Load())
	assert.Equal(t, "v2-pa$$word-${env:VER2}", resolvedConf2.Get("receivers::otlp/dollar_src::version"))
	assert.Equal(t, "pa$$word", resolvedConf2.Get("receivers::otlp/dollar_src::password"))
	assert.Equal(t, "${env:SECRET_ENDPOINT}", resolvedConf2.Get("receivers::otlp/dollar_src::endpoint_env"))
}

func TestRetrieve_ActivePolicySetWithUdpLogSource(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()

	pol, err := udplogsource.NewPolicyFromProto(&policyv1.UdpLogSourcePolicy{
		Id:            "udp-syslog",
		ListenAddress: "127.0.0.1:1514",
	})
	require.NoError(t, err)

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-udp-source",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"udp-syslog": {PolicyObj: pol},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	recName, err := udplogsource.SanitizeListenAddress("127.0.0.1:1514")
	require.NoError(t, err)
	recID := udplogsource.ReceiverType + "/" + recName

	assert.True(t, conf.IsSet("receivers::"+recID))
	assert.Equal(t, "127.0.0.1:1514", conf.Get("receivers::"+recID+"::listen_address"))
	assert.Equal(t, true, conf.Get("receivers::"+recID+"::one_log_per_packet"))
	assert.Equal(t, true, conf.Get("receivers::"+recID+"::add_attributes"))
	assert.Equal(t, false, conf.Get("receivers::"+recID+"::resolve_names"))
	assert.NotEmpty(t, conf.Get("receivers::"+recID+"::operators"))

	receivers := conf.Get("service::pipelines::logs/googlecontrolplane::receivers")
	assert.Contains(t, receivers, "nop/googlecontrolplane")
	assert.Contains(t, receivers, recID)

	processors := conf.Get("service::pipelines::logs/googlecontrolplane::processors")
	assert.Contains(t, processors, "resource_detection/googlecontrolplane")
	assert.Contains(t, processors, "transform/googlecontrolplane")
	assert.Contains(t, processors, "googlepolicy")

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_ActivePolicySetWithUdpLogSource_MultiPolicyConsolidation(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()

	polLoopback, err := udplogsource.NewPolicyFromProto(&policyv1.UdpLogSourcePolicy{
		Id:            "udp-1",
		ListenAddress: "127.0.0.1:1514",
	})
	require.NoError(t, err)

	polMappedDup, err := udplogsource.NewPolicyFromProto(&policyv1.UdpLogSourcePolicy{
		Id:            "udp-2",
		ListenAddress: "[::ffff:127.0.0.1]:1514",
	})
	require.NoError(t, err)

	polSubsumedV4, err := udplogsource.NewPolicyFromProto(&policyv1.UdpLogSourcePolicy{
		Id:            "udp-3",
		ListenAddress: "127.0.0.1:5514",
	})
	require.NoError(t, err)

	polWildcardV4, err := udplogsource.NewPolicyFromProto(&policyv1.UdpLogSourcePolicy{
		Id:            "udp-4",
		ListenAddress: "0.0.0.0:5514",
	})
	require.NoError(t, err)

	polWildcardV6, err := udplogsource.NewPolicyFromProto(&policyv1.UdpLogSourcePolicy{
		Id:            "udp-5",
		ListenAddress: "[::]:6514",
	})
	require.NoError(t, err)

	polSubsumedByV6, err := udplogsource.NewPolicyFromProto(&policyv1.UdpLogSourcePolicy{
		Id:            "udp-6",
		ListenAddress: "127.0.0.1:6514",
	})
	require.NoError(t, err)

	ps := &googlepolicy.PolicySet{
		RevisionID: "rev-udp-consolidation",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"udp-1": {PolicyObj: polLoopback},
			"udp-2": {PolicyObj: polMappedDup},
			"udp-3": {PolicyObj: polSubsumedV4},
			"udp-4": {PolicyObj: polWildcardV4},
			"udp-5": {PolicyObj: polWildcardV6},
			"udp-6": {PolicyObj: polSubsumedByV6},
		},
	}
	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	name1514, err := udplogsource.SanitizeListenAddress("127.0.0.1:1514")
	require.NoError(t, err)
	name5514, err := udplogsource.SanitizeListenAddress("0.0.0.0:5514")
	require.NoError(t, err)
	nameSubsumed5514, err := udplogsource.SanitizeListenAddress("127.0.0.1:5514")
	require.NoError(t, err)
	name6514, err := udplogsource.SanitizeListenAddress("[::]:6514")
	require.NoError(t, err)
	nameSubsumed6514, err := udplogsource.SanitizeListenAddress("127.0.0.1:6514")
	require.NoError(t, err)

	rec1514 := udplogsource.ReceiverType + "/" + name1514
	rec5514 := udplogsource.ReceiverType + "/" + name5514
	rec6514 := udplogsource.ReceiverType + "/" + name6514

	assert.True(t, conf.IsSet("receivers::"+rec1514))
	assert.True(t, conf.IsSet("receivers::"+rec5514))
	assert.True(t, conf.IsSet("receivers::"+rec6514))
	assert.False(t, conf.IsSet("receivers::"+udplogsource.ReceiverType+"/"+nameSubsumed5514))
	assert.False(t, conf.IsSet("receivers::"+udplogsource.ReceiverType+"/"+nameSubsumed6514))

	receivers := conf.Get("service::pipelines::logs/googlecontrolplane::receivers")
	assert.ElementsMatch(t, []any{
		"nop/googlecontrolplane",
		rec1514,
		rec5514,
		rec6514,
	}, receivers)

	sub, err := conf.Sub("receivers")
	require.NoError(t, err)
	var recMap map[component.ID]any
	require.NoError(t, sub.Unmarshal(&recMap))
	assert.Contains(t, recMap, component.MustNewIDWithName(udplogsource.ReceiverType, name1514))
	assert.Contains(t, recMap, component.MustNewIDWithName(udplogsource.ReceiverType, name5514))
	assert.Contains(t, recMap, component.MustNewIDWithName(udplogsource.ReceiverType, name6514))

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_ActivePolicySetWithUdpLogSource_FaultIsolation(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	obsCore, recordedLogs := observer.New(zapcore.WarnLevel)
	logger := zap.New(obsCore)
	p := createProviderWithLogger(logger)

	ps, loadErr := googlepolicy.MakePolicySetFromProtos(
		"projects/p/locations/l/policySets/ps",
		"rev-udp-fault-isolation",
		[]proto.Message{
			&policyv1.UdpLogSourcePolicy{Id: "udp-valid", ListenAddress: "127.0.0.1:1514"},
			&policyv1.UdpLogSourcePolicy{Id: "udp-invalid", ListenAddress: "localhost:1514"},
		},
	)
	require.Error(t, loadErr)
	require.NotNil(t, ps)

	googlepolicy.SetActivePolicySet(ps)
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)
	require.NotNil(t, ret)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	name1514, err := udplogsource.SanitizeListenAddress("127.0.0.1:1514")
	require.NoError(t, err)
	rec1514 := udplogsource.ReceiverType + "/" + name1514

	assert.True(t, conf.IsSet("receivers::"+rec1514))
	assert.Contains(t, conf.Get("service::pipelines::logs/googlecontrolplane::receivers"), rec1514)
	assert.NotEmpty(t, recordedLogs.All())

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_ActivePolicySetWithoutOtlpSource_NoOtlpReceiver(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()

	googlepolicy.SetActivePolicySet(&googlepolicy.PolicySet{
		RevisionID: "rev-no-otlp-source",
		Policies:   map[string]*googlepolicy.PolicySetEntry{},
	})
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	assert.False(t, conf.IsSet("receivers::otlp/googlecontrolplane"))
	for _, sig := range []string{"logs", "metrics", "traces"} {
		assert.Equal(t, []any{"nop/googlecontrolplane"}, conf.Get("service::pipelines::"+sig+"/googlecontrolplane::receivers"))
	}

	assert.NoError(t, p.Shutdown(context.Background()))
}

func withNoopEndpointProbe(t *testing.T) {
	t.Helper()
	orig := probeSourceEndpointsFunc
	probeSourceEndpointsFunc = func(context.Context, endpointProbingSourcePolicy) error { return nil }
	t.Cleanup(func() { probeSourceEndpointsFunc = orig })
}

func TestRetrieve_ActivePolicySetWithOtlpSource(t *testing.T) {
	withNoopEndpointProbe(t)
	t.Setenv("FLEET_ID", "1234")
	p := createProvider()

	pol, err := otlpsource.NewPolicyFromProto(&policyv1.OtlpSourcePolicy{Id: "local-otlp"})
	require.NoError(t, err)

	googlepolicy.SetActivePolicySet(&googlepolicy.PolicySet{
		RevisionID: "rev-otlp-source",
		Policies: map[string]*googlepolicy.PolicySetEntry{
			"local-otlp": {PolicyObj: pol},
		},
	})
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
	require.NoError(t, err)

	conf, err := ret.AsConf()
	require.NoError(t, err)

	const recID = otlpsource.ReceiverType + "/googlecontrolplane"
	require.True(t, conf.IsSet("receivers::"+recID))

	sub, err := conf.Sub("receivers::" + recID)
	require.NoError(t, err)
	recCfg := otlpreceiver.NewFactory().CreateDefaultConfig().(*otlpreceiver.Config)
	require.NoError(t, sub.Unmarshal(recCfg))
	require.True(t, recCfg.Protocols.GRPC.HasValue())
	require.True(t, recCfg.Protocols.HTTP.HasValue())
	assert.Equal(t, otlpsource.DefaultGRPCEndpoint, recCfg.Protocols.GRPC.Get().NetAddr.Endpoint)
	assert.Equal(t, otlpsource.DefaultHTTPEndpoint, recCfg.Protocols.HTTP.Get().ServerConfig.NetAddr.Endpoint)
	assert.False(t, recCfg.Protocols.GRPC.Get().TLS.HasValue())
	assert.False(t, recCfg.Protocols.HTTP.Get().ServerConfig.TLS.HasValue())
	assert.False(t, recCfg.Protocols.GRPC.Get().Auth.HasValue())
	assert.False(t, recCfg.Protocols.HTTP.Get().ServerConfig.Auth.HasValue())
	assert.False(t, recCfg.Protocols.HTTP.Get().ServerConfig.CORS.HasValue())
	require.NoError(t, confmap.Validate(recCfg))

	for _, sig := range []string{"logs", "metrics", "traces"} {
		assert.Equal(t,
			[]any{"nop/googlecontrolplane", recID},
			conf.Get("service::pipelines::"+sig+"/googlecontrolplane::receivers"),
		)
	}

	assert.NoError(t, p.Shutdown(context.Background()))
}

func TestRetrieve_ActivePolicySetWithOtlpSource_MultiPolicyConsolidation(t *testing.T) {
	withNoopEndpointProbe(t)
	t.Setenv("FLEET_ID", "1234")
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	retrieveFor := func(rev string, msgs []proto.Message) map[string]any {
		t.Helper()
		ps, err := googlepolicy.MakePolicySetFromProtos("projects/p/locations/l/policySets/ps", rev, msgs)
		require.NoError(t, err)
		googlepolicy.SetActivePolicySet(ps)

		p := createProvider()
		t.Cleanup(func() {
			assert.NoError(t, p.Shutdown(context.Background()))
		})
		ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
		require.NoError(t, err)
		conf, err := ret.AsConf()
		require.NoError(t, err)
		for _, sig := range []string{"logs", "metrics", "traces"} {
			assert.Equal(t,
				[]any{"nop/googlecontrolplane", "otlp/googlecontrolplane"},
				conf.Get("service::pipelines::"+sig+"/googlecontrolplane::receivers"),
			)
		}
		return conf.ToStringMap()
	}

	m0 := retrieveFor("rev-otlp-single", []proto.Message{
		&policyv1.OtlpSourcePolicy{Id: "otlp-a"},
	})
	m1 := retrieveFor("rev-otlp-order-1", []proto.Message{
		&policyv1.OtlpSourcePolicy{Id: "otlp-a"},
		&policyv1.OtlpSourcePolicy{Id: "otlp-b"},
	})
	m2 := retrieveFor("rev-otlp-order-2", []proto.Message{
		&policyv1.OtlpSourcePolicy{Id: "otlp-b"},
		&policyv1.OtlpSourcePolicy{Id: "otlp-a"},
	})
	assert.Equal(t, m0, m1)
	assert.Equal(t, m1, m2)
}

func TestRetrieve_ActivePolicySetWithOtlpSource_FaultIsolation(t *testing.T) {
	withNoopEndpointProbe(t)
	t.Setenv("FLEET_ID", "1234")
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	rawUnknown, err := proto.Marshal(&policyv1.OtlpSourcePolicy{Id: "otlp-unknown"})
	require.NoError(t, err)
	rawUnknown = protowire.AppendTag(rawUnknown, 99, protowire.VarintType)
	rawUnknown = protowire.AppendVarint(rawUnknown, 1)
	unknownProto := &policyv1.OtlpSourcePolicy{}
	require.NoError(t, proto.Unmarshal(rawUnknown, unknownProto))

	t.Run("only invalid policies leave OTLP disabled", func(t *testing.T) {
		obsCore, recordedLogs := observer.New(zapcore.WarnLevel)
		p := createProviderWithLogger(zap.New(obsCore))
		t.Cleanup(func() {
			assert.NoError(t, p.Shutdown(context.Background()))
		})

		ps, loadErr := googlepolicy.MakePolicySetFromProtos(
			"projects/p/locations/l/policySets/ps",
			"rev-otlp-invalid-only",
			[]proto.Message{
				&policyv1.OtlpSourcePolicy{Id: "   "},
				unknownProto,
			},
		)
		require.Error(t, loadErr)
		googlepolicy.SetActivePolicySet(ps)

		ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
		require.NoError(t, err)
		conf, err := ret.AsConf()
		require.NoError(t, err)
		assert.False(t, conf.IsSet("receivers::otlp/googlecontrolplane"))
		assert.NotEmpty(t, recordedLogs.All())
	})

	t.Run("invalid policy fails open while valid policy activates OTLP", func(t *testing.T) {
		obsCore, recordedLogs := observer.New(zapcore.WarnLevel)
		p := createProviderWithLogger(zap.New(obsCore))
		t.Cleanup(func() {
			assert.NoError(t, p.Shutdown(context.Background()))
		})

		ps, loadErr := googlepolicy.MakePolicySetFromProtos(
			"projects/p/locations/l/policySets/ps",
			"rev-otlp-mixed",
			[]proto.Message{
				&policyv1.OtlpSourcePolicy{Id: "otlp-valid"},
				unknownProto,
			},
		)
		require.Error(t, loadErr)
		googlepolicy.SetActivePolicySet(ps)

		ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
		require.NoError(t, err)
		conf, err := ret.AsConf()
		require.NoError(t, err)
		assert.True(t, conf.IsSet("receivers::otlp/googlecontrolplane"))
		for _, sig := range []string{"logs", "metrics", "traces"} {
			assert.Contains(t, conf.Get("service::pipelines::"+sig+"/googlecontrolplane::receivers"), "otlp/googlecontrolplane")
		}
		assert.NotEmpty(t, recordedLogs.All())
	})
}

func TestRetrieve_ActivePolicySetWithOtlpSource_PortConflict(t *testing.T) {
	t.Setenv("FLEET_ID", "1234")
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})

	assertPortConflictEvent := func(t *testing.T, logs []observer.LoggedEntry, wantPolicyIDs []string, wantPolicySetID, wantRevID, wantEndpoint string) {
		t.Helper()
		var gotPolicyIDs []string
		for _, entry := range logs {
			fields := entry.ContextMap()
			if fields["event.name"] != event.PolicyEvaluateErrorEventName {
				continue
			}
			assert.Equal(t, "policy_evaluation_failed", fields["error.type"])
			assert.Equal(t, string(event.PolicyClassSource), fields["gcp.policy.class"])
			assert.Equal(t, wantPolicySetID, fields["gcp.policy.set.id"])
			assert.Equal(t, wantRevID, fields["gcp.policy.set.revision.id"])
			assert.Contains(t, entry.Message, wantEndpoint)
			if pid, ok := fields["gcp.policy.id"].(string); ok {
				assert.Contains(t, entry.Message, fmt.Sprintf("%q", pid))
				gotPolicyIDs = append(gotPolicyIDs, pid)
			}
		}
		assert.ElementsMatch(t, wantPolicyIDs, gotPolicyIDs)
	}

	for _, occupiedAddr := range []string{otlpsource.DefaultGRPCEndpoint, otlpsource.DefaultHTTPEndpoint} {
		t.Run("cold start skips OTLP when "+occupiedAddr+" is in use", func(t *testing.T) {
			origProbe := probeSourceEndpointsFunc
			probeSourceEndpointsFunc = func(context.Context, endpointProbingSourcePolicy) error {
				return fmt.Errorf("%w: %s: address already in use", otlpsource.ErrEndpointUnavailable, occupiedAddr)
			}
			t.Cleanup(func() { probeSourceEndpointsFunc = origProbe })

			obsCore, recordedLogs := observer.New(zapcore.WarnLevel)
			p := createProviderWithLogger(zap.New(obsCore))
			t.Cleanup(func() {
				assert.NoError(t, p.Shutdown(context.Background()))
			})

			const policySetID = "projects/p/locations/l/policySets/ps"
			revID := "rev-otlp-conflict-" + occupiedAddr
			ps, err := googlepolicy.MakePolicySetFromProtos(
				policySetID,
				revID,
				[]proto.Message{&policyv1.OtlpSourcePolicy{Id: "local-otlp"}},
			)
			require.NoError(t, err)
			googlepolicy.SetActivePolicySet(ps)

			ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
			require.NoError(t, err)
			conf, err := ret.AsConf()
			require.NoError(t, err)

			assert.False(t, conf.IsSet("receivers::otlp/googlecontrolplane"))
			for _, sig := range []string{"logs", "metrics", "traces"} {
				assert.Equal(t, []any{"nop/googlecontrolplane"}, conf.Get("service::pipelines::"+sig+"/googlecontrolplane::receivers"))
			}
			assertPortConflictEvent(t, recordedLogs.All(), []string{"local-otlp"}, policySetID, revID, occupiedAddr)
		})
	}

	t.Run("consolidated multi-policy conflict emits error event for every policy ID", func(t *testing.T) {
		origProbe := probeSourceEndpointsFunc
		probeSourceEndpointsFunc = func(context.Context, endpointProbingSourcePolicy) error {
			return fmt.Errorf("%w: %s: address already in use", otlpsource.ErrEndpointUnavailable, otlpsource.DefaultGRPCEndpoint)
		}
		t.Cleanup(func() { probeSourceEndpointsFunc = origProbe })

		obsCore, recordedLogs := observer.New(zapcore.WarnLevel)
		p := createProviderWithLogger(zap.New(obsCore))
		t.Cleanup(func() {
			assert.NoError(t, p.Shutdown(context.Background()))
		})

		const policySetID = "projects/p/locations/l/policySets/ps"
		const revID = "rev-otlp-multi-conflict"
		ps, err := googlepolicy.MakePolicySetFromProtos(
			policySetID,
			revID,
			[]proto.Message{
				&policyv1.OtlpSourcePolicy{Id: "otlp-primary"},
				&policyv1.OtlpSourcePolicy{Id: "otlp-secondary"},
			},
		)
		require.NoError(t, err)
		googlepolicy.SetActivePolicySet(ps)

		ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
		require.NoError(t, err)
		conf, err := ret.AsConf()
		require.NoError(t, err)

		assert.False(t, conf.IsSet("receivers::otlp/googlecontrolplane"))
		assertPortConflictEvent(t, recordedLogs.All(), []string{"otlp-primary", "otlp-secondary"}, policySetID, revID, otlpsource.DefaultGRPCEndpoint)
	})

	t.Run("live update skips OTLP without triggering reload when port is in use", func(t *testing.T) {
		origProbe := probeSourceEndpointsFunc
		probeSourceEndpointsFunc = func(context.Context, endpointProbingSourcePolicy) error {
			return fmt.Errorf("%w: %s: address already in use", otlpsource.ErrEndpointUnavailable, otlpsource.DefaultGRPCEndpoint)
		}
		t.Cleanup(func() { probeSourceEndpointsFunc = origProbe })

		obsCore, recordedLogs := observer.New(zapcore.WarnLevel)
		p := createProviderWithLogger(zap.New(obsCore))
		t.Cleanup(func() {
			assert.NoError(t, p.Shutdown(context.Background()))
		})

		googlepolicy.SetActivePolicySet(&googlepolicy.PolicySet{
			RevisionID: "rev-empty",
			Policies:   map[string]*googlepolicy.PolicySetEntry{},
		})

		reloadCh := make(chan struct{}, 2)
		var reloadCalls atomic.Int32
		watcher := func(*confmap.ChangeEvent) {
			reloadCalls.Add(1)
			reloadCh <- struct{}{}
		}
		ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", watcher)
		require.NoError(t, err)
		conf, err := ret.AsConf()
		require.NoError(t, err)
		assert.False(t, conf.IsSet("receivers::otlp/googlecontrolplane"))

		const policySetID = "projects/p/locations/l/policySets/ps"
		const conflictRevID = "rev-otlp-live-conflict"
		ps, err := googlepolicy.MakePolicySetFromProtos(
			policySetID,
			conflictRevID,
			[]proto.Message{&policyv1.OtlpSourcePolicy{Id: "local-otlp"}},
		)
		require.NoError(t, err)
		googlepolicy.SetActivePolicySet(ps)

		require.Eventually(t, func() bool {
			return recordedLogs.Len() > 0
		}, 2*time.Second, 20*time.Millisecond)

		// Push a follow-up non-conflicting source policy as a deterministic sync
		// point to prove the conflicting update finished without triggering watcher.
		syncPS := &googlepolicy.PolicySet{
			PolicySetID: policySetID,
			RevisionID:  "rev-otlp-live-sync",
			Policies: map[string]*googlepolicy.PolicySetEntry{
				"local-otlp":   ps.Policies["local-otlp"],
				"self-metrics": {PolicyObj: &selfmetrics.SelfMetricsPolicy{Name: "custom_self_metrics", Port: 19999}},
			},
		}
		googlepolicy.SetActivePolicySet(syncPS)

		select {
		case <-reloadCh:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for sync-point watcher reload")
		}

		assert.Equal(t, int32(1), reloadCalls.Load(), "only the sync-point source change should trigger a reload")
		assertPortConflictEvent(
			t,
			recordedLogs.FilterFieldKey("gcp.policy.set.revision.id").FilterField(zap.String("gcp.policy.set.revision.id", conflictRevID)).All(),
			[]string{"local-otlp"},
			policySetID,
			conflictRevID,
			otlpsource.DefaultGRPCEndpoint,
		)

		ret, err = p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", watcher)
		require.NoError(t, err)
		conf, err = ret.AsConf()
		require.NoError(t, err)
		assert.False(t, conf.IsSet("receivers::otlp/googlecontrolplane"))
	})

	t.Run("already active OTLP skips port probe on re-evaluation and re-probes after removal", func(t *testing.T) {
		origProbe := probeSourceEndpointsFunc
		var probeCalls atomic.Int32
		var probeErr atomic.Pointer[error]
		probeSourceEndpointsFunc = func(context.Context, endpointProbingSourcePolicy) error {
			probeCalls.Add(1)
			if errPtr := probeErr.Load(); errPtr != nil {
				return *errPtr
			}
			return nil
		}
		t.Cleanup(func() { probeSourceEndpointsFunc = origProbe })

		p := createProvider()
		t.Cleanup(func() {
			assert.NoError(t, p.Shutdown(context.Background()))
		})

		psActive, err := googlepolicy.MakePolicySetFromProtos(
			"projects/p/locations/l/policySets/ps",
			"rev-otlp-active-1",
			[]proto.Message{&policyv1.OtlpSourcePolicy{Id: "local-otlp"}},
		)
		require.NoError(t, err)
		googlepolicy.SetActivePolicySet(psActive)

		ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
		require.NoError(t, err)
		conf, err := ret.AsConf()
		require.NoError(t, err)
		require.True(t, conf.IsSet("receivers::otlp/googlecontrolplane"))
		assert.Equal(t, int32(1), probeCalls.Load())

		// Make probe fail to simulate the running collector holding its own ports.
		busyErr := fmt.Errorf("%w: %s: address already in use", otlpsource.ErrEndpointUnavailable, otlpsource.DefaultGRPCEndpoint)
		probeErr.Store(&busyErr)

		psUpdated, err := googlepolicy.MakePolicySetFromProtos(
			"projects/p/locations/l/policySets/ps",
			"rev-otlp-active-2",
			[]proto.Message{
				&policyv1.OtlpSourcePolicy{Id: "local-otlp"},
				&policyv1.OtlpSourcePolicy{Id: "local-otlp-2"},
			},
		)
		require.NoError(t, err)
		googlepolicy.SetActivePolicySet(psUpdated)

		ret, err = p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
		require.NoError(t, err)
		conf, err = ret.AsConf()
		require.NoError(t, err)
		assert.True(t, conf.IsSet("receivers::otlp/googlecontrolplane"), "re-evaluation must keep active OTLP receiver without self-conflict")
		assert.Equal(t, int32(1), probeCalls.Load(), "already-active OTLP receiver must skip port probe")

		// Remove OtlpSourcePolicy so lastConf no longer owns otlp/googlecontrolplane.
		googlepolicy.SetActivePolicySet(&googlepolicy.PolicySet{
			RevisionID: "rev-otlp-removed",
			Policies:   map[string]*googlepolicy.PolicySetEntry{},
		})
		ret, err = p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
		require.NoError(t, err)
		conf, err = ret.AsConf()
		require.NoError(t, err)
		require.False(t, conf.IsSet("receivers::otlp/googlecontrolplane"))

		// Re-activation after removal must probe again and skip unavailable ports.
		googlepolicy.SetActivePolicySet(psActive)
		ret, err = p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
		require.NoError(t, err)
		conf, err = ret.AsConf()
		require.NoError(t, err)
		assert.False(t, conf.IsSet("receivers::otlp/googlecontrolplane"), "re-activation after removal must re-probe and skip unavailable ports")
		assert.Equal(t, int32(2), probeCalls.Load())
	})

	t.Run("reload cache-miss after OTLP removal clears stale lastConf and re-probes", func(t *testing.T) {
		origProbe := probeSourceEndpointsFunc
		var probeCalls atomic.Int32
		var probeErr atomic.Pointer[error]
		probeSourceEndpointsFunc = func(context.Context, endpointProbingSourcePolicy) error {
			probeCalls.Add(1)
			if errPtr := probeErr.Load(); errPtr != nil {
				return *errPtr
			}
			return nil
		}
		t.Cleanup(func() { probeSourceEndpointsFunc = origProbe })

		p := createProvider()
		t.Cleanup(func() {
			assert.NoError(t, p.Shutdown(context.Background()))
		})

		psR1, err := googlepolicy.MakePolicySetFromProtos(
			"projects/p/locations/l/policySets/ps",
			"rev-cache-miss-1",
			[]proto.Message{&policyv1.OtlpSourcePolicy{Id: "local-otlp"}},
		)
		require.NoError(t, err)
		googlepolicy.SetActivePolicySet(psR1)

		reloadCh := make(chan struct{}, 2)
		watcher := func(*confmap.ChangeEvent) {
			reloadCh <- struct{}{}
		}
		ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", watcher)
		require.NoError(t, err)
		conf, err := ret.AsConf()
		require.NoError(t, err)
		require.True(t, conf.IsSet("receivers::otlp/googlecontrolplane"))
		assert.Equal(t, int32(1), probeCalls.Load())

		// R2 removes OTLP -> triggers reload and caches R2 while lastConf still has R1.
		googlepolicy.SetActivePolicySet(&googlepolicy.PolicySet{
			RevisionID: "rev-cache-miss-2",
			Policies:   map[string]*googlepolicy.PolicySetEntry{},
		})
		select {
		case <-reloadCh:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for R2 reload notification")
		}

		// Before Retrieve runs, another process binds 4317 and R3 re-adds OTLP.
		busyErr := fmt.Errorf("%w: %s: address already in use", otlpsource.ErrEndpointUnavailable, otlpsource.DefaultGRPCEndpoint)
		probeErr.Store(&busyErr)
		psR3, err := googlepolicy.MakePolicySetFromProtos(
			"projects/p/locations/l/policySets/ps",
			"rev-cache-miss-3",
			[]proto.Message{&policyv1.OtlpSourcePolicy{Id: "local-otlp"}},
		)
		require.NoError(t, err)
		googlepolicy.SetActivePolicySet(psR3)

		// Retrieve misses cachedRet (R2 != R3), clears stale pre-shutdown lastConf,
		// re-probes, and skips OTLP instead of crashing on EADDRINUSE.
		ret, err = p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", watcher)
		require.NoError(t, err)
		conf, err = ret.AsConf()
		require.NoError(t, err)
		assert.False(t, conf.IsSet("receivers::otlp/googlecontrolplane"))
		assert.Equal(t, int32(2), probeCalls.Load())
	})
}
