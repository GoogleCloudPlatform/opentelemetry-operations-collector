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

package googlecontrolplaneconverter

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/components/google-built-opentelemetry-collector/provider/googlecontrolplaneprovider"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/confmap/provider/envprovider"
	"go.opentelemetry.io/collector/confmap/provider/fileprovider"
	"go.uber.org/zap"
)

func resetPolicyState(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		for googlepolicy.ActivePolicySet() != nil {
			googlepolicy.RollbackActivePolicySet()
		}
	})
}

func fileURIPath(dir string) string {
	p := filepath.ToSlash(dir)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return p
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

func TestConvert_NoKey(t *testing.T) {
	conv := NewFactory().Create(confmap.ConverterSettings{Logger: zap.NewNop()})
	conf := confmap.NewFromStringMap(map[string]any{
		"receivers": map[string]any{
			"otlp": map[string]any{},
		},
		"service": map[string]any{
			"pipelines": map[string]any{
				"logs": map[string]any{
					"receivers": []any{"otlp"},
				},
			},
		},
	})

	require.NoError(t, conv.Convert(context.Background(), conf))
	assert.False(t, conf.IsSet(configKey))
	assert.Equal(t, []any{"otlp"}, conf.Get("service::pipelines::logs::receivers"))
}

func TestConvert_NullOrEmptyIsNoOp(t *testing.T) {
	tests := []struct {
		name string
		val  any
	}{
		{name: "null", val: nil},
		{name: "empty map", val: map[string]any{}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			conv := NewFactory().Create(confmap.ConverterSettings{Logger: zap.NewNop()})
			conf := confmap.NewFromStringMap(map[string]any{
				configKey: tc.val,
				"receivers": map[string]any{
					"otlp": map[string]any{},
				},
			})

			require.NoError(t, conv.Convert(context.Background(), conf))
			assert.False(t, conf.IsSet(configKey))
			assert.True(t, conf.IsSet("receivers::otlp"))
		})
	}
}

func TestConvert_InvalidTypes(t *testing.T) {
	tests := []struct {
		name string
		val  any
	}{
		{name: "unexpanded uri string", val: "xds://controlplane.googleapis.com"},
		{name: "slice", val: []any{"a", "b"}},
		{name: "int", val: 42},
		{name: "bool", val: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			conv := NewFactory().Create(confmap.ConverterSettings{Logger: zap.NewNop()})
			conf := confmap.NewFromStringMap(map[string]any{
				configKey: tc.val,
			})

			err := conv.Convert(context.Background(), conf)
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrInvalidConfigType)
		})
	}
}

func TestConvert_UnexpectedTopLevelKeys(t *testing.T) {
	conv := NewFactory().Create(confmap.ConverterSettings{Logger: zap.NewNop()})
	conf := confmap.NewFromStringMap(map[string]any{
		configKey: map[string]any{
			"endpoint":  "controlplane.googleapis.com",
			"fleet_id":  "projects/p/locations/us-central1/fleets/f",
			"receivers": map[string]any{},
		},
	})

	err := conv.Convert(context.Background(), conf)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrUnexpectedTopLevelKey)
	assert.ErrorIs(t, err, ErrInvalidConfigType)
	assert.Contains(t, err.Error(), "[endpoint fleet_id]")
}

func TestResolver_GoogleControlPlaneOnly(t *testing.T) {
	resetPolicyState(t)
	t.Setenv("FLEET_ID", "test-fleet")

	tmpDir := t.TempDir()
	policiesDir := filepath.Join(tmpDir, "policies")
	require.NoError(t, os.MkdirAll(policiesDir, 0o700))

	cfgPath := filepath.Join(tmpDir, "config.yaml")
	writeFile(t, cfgPath, fmt.Sprintf("googlecontrolplane: ${googlecontrolplane:file://%s}\n", fileURIPath(policiesDir)))

	resolver, err := confmap.NewResolver(confmap.ResolverSettings{
		URIs: []string{"file:" + cfgPath},
		ProviderFactories: []confmap.ProviderFactory{
			fileprovider.NewFactory(),
			envprovider.NewFactory(),
			googlecontrolplaneprovider.NewFactory(),
		},
		ConverterFactories: []confmap.ConverterFactory{
			NewFactory(),
		},
		DefaultScheme: "env",
	})
	require.NoError(t, err)
	defer func() { assert.NoError(t, resolver.Shutdown(context.Background())) }()

	conf, err := resolver.Resolve(context.Background())
	require.NoError(t, err)

	assert.False(t, conf.IsSet(configKey))
	assert.True(t, conf.IsSet("receivers::nop/googlecontrolplane"))
	assert.True(t, conf.IsSet("exporters::otlp_grpc/default_gcp_destination"))
	assert.True(t, conf.IsSet("service::pipelines::logs/googlecontrolplane"))
	assert.Equal(t, []any{"nop/googlecontrolplane"}, conf.Get("service::pipelines::logs/googlecontrolplane::receivers"))
}

func TestResolver_LocalOverridesAndMergeAppend(t *testing.T) {
	resetPolicyState(t)
	t.Setenv("FLEET_ID", "test-fleet")

	tmpDir := t.TempDir()
	policiesDir := filepath.Join(tmpDir, "policies")
	require.NoError(t, os.MkdirAll(policiesDir, 0o700))

	cfgPath := filepath.Join(tmpDir, "config.yaml")
	writeFile(t, cfgPath, fmt.Sprintf(`googlecontrolplane: ${googlecontrolplane:file://%s}

extensions:
  health_check: {}

receivers:
  otlp:
  nop/local: {}

exporters:
  debug: {}

service:
  telemetry:
    logs:
      level: debug
  extensions: [health_check]
  pipelines:
    logs/googlecontrolplane:
      receivers: [otlp]
      exporters: [debug]
    traces/local:
      receivers: [nop/local]
      exporters: [debug]
`, fileURIPath(policiesDir)))

	resolver, err := confmap.NewResolver(confmap.ResolverSettings{
		URIs: []string{"file:" + cfgPath},
		ProviderFactories: []confmap.ProviderFactory{
			fileprovider.NewFactory(),
			envprovider.NewFactory(),
			googlecontrolplaneprovider.NewFactory(),
		},
		ConverterFactories: []confmap.ConverterFactory{
			NewFactory(),
		},
		DefaultScheme: "env",
	})
	require.NoError(t, err)
	defer func() { assert.NoError(t, resolver.Shutdown(context.Background())) }()

	conf, err := resolver.Resolve(context.Background())
	require.NoError(t, err)

	// Top-level googlecontrolplane key must be removed.
	assert.False(t, conf.IsSet(configKey))

	// Control plane components and canonical processors survive.
	assert.True(t, conf.IsSet("receivers::nop/googlecontrolplane"))
	assert.True(t, conf.IsSet("exporters::otlp_grpc/default_gcp_destination"))
	assert.True(t, conf.IsSet("processors::googlepolicy"))

	// Local components (both nil and empty-map) and independent pipelines survive.
	assert.True(t, conf.IsSet("receivers::otlp"))
	assert.True(t, conf.IsSet("receivers::nop/local"))
	assert.True(t, conf.IsSet("service::pipelines::traces/local"))

	// Local scalar wins over control plane.
	assert.Equal(t, "debug", conf.Get("service::telemetry::logs::level"))

	// mergeAppend lists have control plane entries first, local entries appended.
	logReceivers := conf.Get("service::pipelines::logs/googlecontrolplane::receivers").([]any)
	assert.Equal(t, []any{"nop/googlecontrolplane", "otlp"}, logReceivers)

	logExporters := conf.Get("service::pipelines::logs/googlecontrolplane::exporters").([]any)
	assert.Equal(t, []any{"otlp_grpc/default_gcp_destination", "debug"}, logExporters)

	exts := conf.Get("service::extensions").([]any)
	assert.Contains(t, exts, "googleclientauth/default_gcp_destination")
	assert.Contains(t, exts, "file_storage/googlecontrolplane")
	assert.Equal(t, "health_check", exts[len(exts)-1])
}

func TestResolver_NestedEnvVarInURI(t *testing.T) {
	resetPolicyState(t)
	t.Setenv("FLEET_ID", "test-fleet")

	tmpDir := t.TempDir()
	policiesDir := filepath.Join(tmpDir, "policies")
	require.NoError(t, os.MkdirAll(policiesDir, 0o700))
	t.Setenv("TEST_POLICY_DIR", fileURIPath(policiesDir))

	cfgPath := filepath.Join(tmpDir, "config.yaml")
	writeFile(t, cfgPath, "googlecontrolplane: ${googlecontrolplane:file://${env:TEST_POLICY_DIR}}\n")

	resolver, err := confmap.NewResolver(confmap.ResolverSettings{
		URIs: []string{"file:" + cfgPath},
		ProviderFactories: []confmap.ProviderFactory{
			fileprovider.NewFactory(),
			envprovider.NewFactory(),
			googlecontrolplaneprovider.NewFactory(),
		},
		ConverterFactories: []confmap.ConverterFactory{
			NewFactory(),
		},
		DefaultScheme: "env",
	})
	require.NoError(t, err)
	defer func() { assert.NoError(t, resolver.Shutdown(context.Background())) }()

	conf, err := resolver.Resolve(context.Background())
	require.NoError(t, err)
	assert.False(t, conf.IsSet(configKey))
	assert.True(t, conf.IsSet("service::pipelines::logs/googlecontrolplane"))
}

func TestResolver_OverlayNullDisablesControlPlane(t *testing.T) {
	resetPolicyState(t)

	tmpDir := t.TempDir()
	basePath := filepath.Join(tmpDir, "base.yaml")
	overridePath := filepath.Join(tmpDir, "override.yaml")

	writeFile(t, basePath, `googlecontrolplane: ${googlecontrolplane:file:///does/not/exist}
receivers:
  otlp: {}
`)
	writeFile(t, overridePath, "googlecontrolplane: null\n")

	resolver, err := confmap.NewResolver(confmap.ResolverSettings{
		URIs: []string{"file:" + basePath, "file:" + overridePath},
		ProviderFactories: []confmap.ProviderFactory{
			fileprovider.NewFactory(),
			envprovider.NewFactory(),
			googlecontrolplaneprovider.NewFactory(),
		},
		ConverterFactories: []confmap.ConverterFactory{
			NewFactory(),
		},
		DefaultScheme: "env",
	})
	require.NoError(t, err)
	defer func() { assert.NoError(t, resolver.Shutdown(context.Background())) }()

	conf, err := resolver.Resolve(context.Background())
	require.NoError(t, err)
	assert.False(t, conf.IsSet(configKey))
	assert.True(t, conf.IsSet("receivers::otlp"))
	assert.False(t, conf.IsSet("receivers::nop/googlecontrolplane"))
}

func TestResolver_HotReloadViaWatch(t *testing.T) {
	resetPolicyState(t)
	t.Setenv("FLEET_ID", "test-fleet")

	tmpDir := t.TempDir()
	policiesDir := filepath.Join(tmpDir, "policies")
	require.NoError(t, os.MkdirAll(policiesDir, 0o700))

	cfgPath := filepath.Join(tmpDir, "config.yaml")
	writeFile(t, cfgPath, fmt.Sprintf(`googlecontrolplane: ${googlecontrolplane:file://%s}

receivers:
  otlp: {}

service:
  pipelines:
    logs/googlecontrolplane:
      receivers: [otlp]
`, fileURIPath(policiesDir)))

	resolver, err := confmap.NewResolver(confmap.ResolverSettings{
		URIs: []string{"file:" + cfgPath},
		ProviderFactories: []confmap.ProviderFactory{
			fileprovider.NewFactory(),
			envprovider.NewFactory(),
			googlecontrolplaneprovider.NewFactory(),
		},
		ConverterFactories: []confmap.ConverterFactory{
			NewFactory(),
		},
		DefaultScheme: "env",
	})
	require.NoError(t, err)
	defer func() { assert.NoError(t, resolver.Shutdown(context.Background())) }()

	// Initial resolve: no source policies yet.
	conf1, err := resolver.Resolve(context.Background())
	require.NoError(t, err)
	assert.False(t, conf1.IsSet(configKey))
	assert.Equal(t, []any{"nop/googlecontrolplane", "otlp"}, conf1.Get("service::pipelines::logs/googlecontrolplane::receivers"))

	// Drop a file_log_source policy into the watched directory.
	policyJSON := `{
  "type": "file_log_source",
  "id": "app_logs",
  "included_paths": ["/var/log/app/*.log"]
}`
	writeFile(t, filepath.Join(policiesDir, "01-filelog.json"), policyJSON)

	// Resolver.Watch() must receive the reload notification from googlecontrolplaneprovider.
	select {
	case watchErr := <-resolver.Watch():
		require.NoError(t, watchErr)
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for Resolver.Watch() reload notification")
	}

	// Re-resolve after reload: new filelog receiver is present AND local otlp receiver stays appended.
	conf2, err := resolver.Resolve(context.Background())
	require.NoError(t, err)
	assert.False(t, conf2.IsSet(configKey))
	logReceivers := conf2.Get("service::pipelines::logs/googlecontrolplane::receivers").([]any)
	assert.Contains(t, logReceivers, "nop/googlecontrolplane")
	assert.Contains(t, logReceivers, "otlp")
	assert.Len(t, logReceivers, 3, "expected nop/googlecontrolplane, filelog source receiver, and local otlp")
}
