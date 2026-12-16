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

package aliasconverter

import (
	"context"
	"testing"

	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/confmap"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func newTestConverter(active bool) (*converter, *observer.ObservedLogs) {
	core, logs := observer.New(zapcore.WarnLevel)
	return newConverter(zap.New(core), func() bool { return active }), logs
}

type observedWarning struct {
	oldID    string
	newID    string
	location string
}

func collectWarnings(logs *observer.ObservedLogs) []observedWarning {
	entries := logs.All()
	got := make([]observedWarning, 0, len(entries))
	for _, entry := range entries {
		ctx := entry.ContextMap()
		oldID, _ := ctx["old_id"].(string)
		newID, _ := ctx["new_id"].(string)
		location, _ := ctx["location"].(string)
		got = append(got, observedWarning{
			oldID:    oldID,
			newID:    newID,
			location: location,
		})
	}
	return got
}

func TestConverter_WarnsWithoutMutating(t *testing.T) {
	tests := []struct {
		name         string
		active       bool
		input        map[string]any
		wantWarnings []observedWarning
	}{
		{
			name:         "nil conf is no-op",
			active:       true,
			input:        nil,
			wantWarnings: []observedWarning{},
		},
		{
			name:   "inactive control plane is no-op",
			active: false,
			input: map[string]any{
				"extensions": map[string]any{
					"google_client_auth/default_gcp_destination": map[string]any{"project": "base"},
					"googleclientauth/default_gcp_destination":   map[string]any{"project": "override"},
				},
			},
			wantWarnings: []observedWarning{},
		},
		{
			name:   "warns on all five deprecated component aliases in deterministic order",
			active: true,
			input: map[string]any{
				"extensions": map[string]any{
					"google_client_auth/default_gcp_destination": map[string]any{"project": "base"},
					"googleclientauth/default_gcp_destination":   map[string]any{"project": "override"},
				},
				"processors": map[string]any{
					"resource_detection/googlecontrolplane":   map[string]any{"timeout": "10s"},
					"resourcedetection/googlecontrolplane":    map[string]any{"timeout": "30s"},
					"resource_detection/default_self_metrics": map[string]any{"timeout": "10s"},
					"resourcedetection/default_self_metrics":  nil,
				},
				"receivers": map[string]any{
					"file_log/googlecontrolplane":                    map[string]any{"include": []any{"/var/log/a.log"}},
					"filelog/googlecontrolplane":                     map[string]any{"include": []any{"/var/log/b.log"}},
					"host_metrics/googlecontrolplane":                map[string]any{"collection_interval": "60s"},
					"hostmetrics/googlecontrolplane":                 map[string]any{"collection_interval": "30s"},
					"windows_event_log/application_9ce1051c5d63c61f": map[string]any{"channel": "Application"},
					"windowseventlog/application_9ce1051c5d63c61f":   map[string]any{"raw": false},
				},
			},
			wantWarnings: []observedWarning{
				{
					oldID:    "googleclientauth/default_gcp_destination",
					newID:    "google_client_auth/default_gcp_destination",
					location: "extensions::googleclientauth/default_gcp_destination",
				},
				{
					oldID:    "resourcedetection/default_self_metrics",
					newID:    "resource_detection/default_self_metrics",
					location: "processors::resourcedetection/default_self_metrics",
				},
				{
					oldID:    "resourcedetection/googlecontrolplane",
					newID:    "resource_detection/googlecontrolplane",
					location: "processors::resourcedetection/googlecontrolplane",
				},
				{
					oldID:    "filelog/googlecontrolplane",
					newID:    "file_log/googlecontrolplane",
					location: "receivers::filelog/googlecontrolplane",
				},
				{
					oldID:    "hostmetrics/googlecontrolplane",
					newID:    "host_metrics/googlecontrolplane",
					location: "receivers::hostmetrics/googlecontrolplane",
				},
				{
					oldID:    "windowseventlog/application_9ce1051c5d63c61f",
					newID:    "windows_event_log/application_9ce1051c5d63c61f",
					location: "receivers::windowseventlog/application_9ce1051c5d63c61f",
				},
			},
		},
		{
			name:   "skips unnamed and unmatched alias entries",
			active: true,
			input: map[string]any{
				"extensions": map[string]any{
					"google_client_auth": map[string]any{},
					"googleclientauth":   map[string]any{"project": "unnamed"},
				},
				"receivers": map[string]any{
					"file_log/googlecontrolplane": map[string]any{"include": []any{"/var/log/a.log"}},
					"filelog/user_custom":         map[string]any{"include": []any{"/var/log/custom.log"}},
				},
			},
			wantWarnings: []observedWarning{},
		},
		{
			name:   "skips malformed non-map section without error",
			active: true,
			input: map[string]any{
				"extensions": "not-a-map",
				"receivers": map[string]any{
					"file_log/googlecontrolplane": map[string]any{"include": []any{"/var/log/a.log"}},
					"filelog/googlecontrolplane":  map[string]any{"include": []any{"/var/log/b.log"}},
				},
			},
			wantWarnings: []observedWarning{
				{
					oldID:    "filelog/googlecontrolplane",
					newID:    "file_log/googlecontrolplane",
					location: "receivers::filelog/googlecontrolplane",
				},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			conv, logs := newTestConverter(tc.active)
			var conf *confmap.Conf
			var before map[string]any
			if tc.input != nil {
				conf = confmap.NewFromStringMap(tc.input)
				before = conf.ToStringMap()
			}

			require.NoError(t, conv.Convert(context.Background(), conf))
			assert.Equal(t, tc.wantWarnings, collectWarnings(logs))
			if conf != nil {
				assert.Equal(t, before, conf.ToStringMap(), "warn-only converter must not mutate conf")
			}
		})
	}
}

func TestConverter_NilLogger(t *testing.T) {
	conv := newConverter(nil, func() bool { return true })
	conf := confmap.NewFromStringMap(map[string]any{
		"receivers": map[string]any{
			"file_log/googlecontrolplane": map[string]any{"include": []any{"/var/log/a.log"}},
			"filelog/googlecontrolplane":  map[string]any{"include": []any{"/var/log/b.log"}},
		},
	})
	require.NoError(t, conv.Convert(context.Background(), conf))
}

func TestNewFactory_RespectsControlPlaneActiveState(t *testing.T) {
	core, logs := observer.New(zapcore.WarnLevel)
	conv := NewFactory().Create(confmap.ConverterSettings{Logger: zap.New(core)})

	conf := confmap.NewFromStringMap(map[string]any{
		"extensions": map[string]any{
			"google_client_auth/default_gcp_destination": map[string]any{"project": "base"},
			"googleclientauth/default_gcp_destination":   map[string]any{"project": "override"},
		},
	})

	require.False(t, googlepolicy.IsControlPlaneActive())
	require.NoError(t, conv.Convert(context.Background(), conf))
	assert.Empty(t, logs.All())

	googlepolicy.RegisterProvider()
	t.Cleanup(googlepolicy.UnregisterProvider)
	require.NoError(t, conv.Convert(context.Background(), conf))
	require.Len(t, logs.All(), 1)
	assert.Equal(t, "googleclientauth/default_gcp_destination", logs.All()[0].ContextMap()["old_id"])
	assert.Equal(t, "google_client_auth/default_gcp_destination", logs.All()[0].ContextMap()["new_id"])
	assert.Equal(t, "base", conf.Get("extensions::google_client_auth/default_gcp_destination::project"))
	assert.Equal(t, "override", conf.Get("extensions::googleclientauth/default_gcp_destination::project"))
}
