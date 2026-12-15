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
	"go.opentelemetry.io/collector/featuregate"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func setMergeAppendGate(t *testing.T, enabled bool) {
	t.Helper()
	const gateID = "confmap.enableMergeAppendOption"
	prev := false
	featuregate.GlobalRegistry().VisitAll(func(g *featuregate.Gate) {
		if g.ID() == gateID {
			prev = g.IsEnabled()
		}
	})
	require.NoError(t, featuregate.GlobalRegistry().Set(gateID, enabled))
	t.Cleanup(func() {
		require.NoError(t, featuregate.GlobalRegistry().Set(gateID, prev))
	})
}

func TestConvertInactiveIsNoOp(t *testing.T) {
	core, logs := observer.New(zapcore.WarnLevel)
	conv := newConverter(zap.New(core), func() bool { return false })

	conf := confmap.NewFromStringMap(map[string]any{
		"extensions": map[string]any{
			"google_client_auth/default_gcp_destination": map[string]any{"project": ""},
			"googleclientauth/default_gcp_destination":   map[string]any{"project": "override"},
		},
	})
	require.NoError(t, conv.Convert(context.Background(), conf))
	assert.Equal(t, "", conf.Get("extensions::google_client_auth/default_gcp_destination::project"))
	assert.True(t, conf.IsSet("extensions::googleclientauth/default_gcp_destination"))
	assert.Empty(t, logs.All())
}

func TestConvertNilConfAndNilLogger(t *testing.T) {
	conv := newConverter(nil, func() bool { return true })
	require.NoError(t, conv.Convert(context.Background(), nil))

	conf := confmap.NewFromStringMap(map[string]any{
		"extensions": map[string]any{
			"google_client_auth/default_gcp_destination": map[string]any{"project": ""},
			"googleclientauth/default_gcp_destination":   map[string]any{"project": "override"},
		},
	})
	require.NoError(t, conv.Convert(context.Background(), conf))
	assert.Equal(t, "override", conf.Get("extensions::google_client_auth/default_gcp_destination::project"))
	assert.False(t, conf.IsSet("extensions::googleclientauth/default_gcp_destination"))
}

func TestConvertMergesBlocksAndRewritesReferences(t *testing.T) {
	setMergeAppendGate(t, true)
	core, logs := observer.New(zapcore.WarnLevel)
	conv := newConverter(zap.New(core), func() bool { return true })

	conf := confmap.NewFromStringMap(map[string]any{
		"extensions": map[string]any{
			"google_client_auth/default_gcp_destination": map[string]any{
				"project":      "",
				"token_header": "authorization",
			},
			"googleclientauth/default_gcp_destination": map[string]any{
				"project": "my-project",
			},
			"http_forwarder": map[string]any{
				"auth": map[string]any{
					"authenticator": "googleclientauth/default_gcp_destination",
				},
			},
		},
		"processors": map[string]any{
			"resource_detection/googlecontrolplane": map[string]any{
				"detectors": []any{"env", "gcp", "system"},
				"timeout":   "10s",
			},
			"resourcedetection/googlecontrolplane": map[string]any{
				"timeout": "30s",
			},
			"resource_detection/default_self_metrics": map[string]any{
				"timeout": "10s",
			},
			"resourcedetection/default_self_metrics": nil,
		},
		"receivers": map[string]any{
			"file_log/googlecontrolplane": map[string]any{
				"include": []any{"/var/log/syslog"},
			},
			"filelog/googlecontrolplane": map[string]any{
				"start_at": "beginning",
			},
			"host_metrics/googlecontrolplane": map[string]any{
				"collection_interval": "60s",
			},
			"hostmetrics/googlecontrolplane": map[string]any{
				"collection_interval": "30s",
			},
			"windows_event_log/application_9ce1051c5d63c61f": map[string]any{
				"channel": "Application",
			},
			"windowseventlog/application_9ce1051c5d63c61f": map[string]any{
				"start_at": "beginning",
			},
			"otlp/custom": map[string]any{
				"protocols": map[string]any{
					"grpc": map[string]any{
						"auth": map[string]any{
							"authenticator": "googleclientauth/default_gcp_destination",
						},
					},
				},
			},
		},
		"exporters": map[string]any{
			"otlp_grpc/staging": map[string]any{
				"auth": map[string]any{
					"authenticator": "googleclientauth/default_gcp_destination",
				},
			},
		},
		"service": map[string]any{
			"extensions": []any{
				"google_client_auth/default_gcp_destination",
				"googlecontrolplane",
				"googleclientauth/default_gcp_destination",
			},
			"pipelines": map[string]any{
				"logs/googlecontrolplane": map[string]any{
					"receivers": []any{
						"file_log/googlecontrolplane",
						"filelog/googlecontrolplane",
						"windowseventlog/application_9ce1051c5d63c61f",
					},
					"processors": []any{
						"resourcedetection/googlecontrolplane",
						"transform/googlecontrolplane",
					},
				},
				"metrics/googlecontrolplane": map[string]any{
					"receivers": []any{"hostmetrics/googlecontrolplane"},
				},
			},
		},
	})

	require.NoError(t, conv.Convert(context.Background(), conf))

	assert.Equal(t, "my-project", conf.Get("extensions::google_client_auth/default_gcp_destination::project"))
	assert.Equal(t, "authorization", conf.Get("extensions::google_client_auth/default_gcp_destination::token_header"))
	assert.False(t, conf.IsSet("extensions::googleclientauth/default_gcp_destination"))

	assert.Equal(t, "30s", conf.Get("processors::resource_detection/googlecontrolplane::timeout"))
	assert.Equal(t, []any{"env", "gcp", "system"}, conf.Get("processors::resource_detection/googlecontrolplane::detectors"))
	assert.False(t, conf.IsSet("processors::resourcedetection/googlecontrolplane"))

	assert.Equal(t, "10s", conf.Get("processors::resource_detection/default_self_metrics::timeout"))
	assert.False(t, conf.IsSet("processors::resourcedetection/default_self_metrics"))

	assert.Equal(t, []any{"/var/log/syslog"}, conf.Get("receivers::file_log/googlecontrolplane::include"))
	assert.Equal(t, "beginning", conf.Get("receivers::file_log/googlecontrolplane::start_at"))
	assert.False(t, conf.IsSet("receivers::filelog/googlecontrolplane"))

	assert.Equal(t, "30s", conf.Get("receivers::host_metrics/googlecontrolplane::collection_interval"))
	assert.False(t, conf.IsSet("receivers::hostmetrics/googlecontrolplane"))

	assert.Equal(t, "Application", conf.Get("receivers::windows_event_log/application_9ce1051c5d63c61f::channel"))
	assert.Equal(t, "beginning", conf.Get("receivers::windows_event_log/application_9ce1051c5d63c61f::start_at"))
	assert.False(t, conf.IsSet("receivers::windowseventlog/application_9ce1051c5d63c61f"))

	assert.Equal(t, "google_client_auth/default_gcp_destination", conf.Get("exporters::otlp_grpc/staging::auth::authenticator"))
	assert.Equal(t, "google_client_auth/default_gcp_destination", conf.Get("extensions::http_forwarder::auth::authenticator"))
	assert.Equal(t, "google_client_auth/default_gcp_destination", conf.Get("receivers::otlp/custom::protocols::grpc::auth::authenticator"))

	assert.Equal(t, []any{
		"google_client_auth/default_gcp_destination",
		"googlecontrolplane",
	}, conf.Get("service::extensions"))
	assert.Equal(t, []any{
		"file_log/googlecontrolplane",
		"windows_event_log/application_9ce1051c5d63c61f",
	}, conf.Get("service::pipelines::logs/googlecontrolplane::receivers"))
	assert.Equal(t, []any{
		"resource_detection/googlecontrolplane",
		"transform/googlecontrolplane",
	}, conf.Get("service::pipelines::logs/googlecontrolplane::processors"))
	assert.Equal(t, []any{
		"host_metrics/googlecontrolplane",
	}, conf.Get("service::pipelines::metrics/googlecontrolplane::receivers"))

	assert.NotEmpty(t, logs.All())
}

func TestConvertLeavesCleanAndUnmatchedComponentsUntouched(t *testing.T) {
	core, logs := observer.New(zapcore.WarnLevel)
	conv := newConverter(zap.New(core), func() bool { return true })

	conf := confmap.NewFromStringMap(map[string]any{
		"extensions": map[string]any{
			"google_client_auth/default_gcp_destination": map[string]any{"project": "p"},
			"google_client_auth":                         map[string]any{"project": "unnamed-canonical"},
			"googleclientauth":                           map[string]any{"project": "unnamed-alias"},
		},
		"receivers": map[string]any{
			"file_log/googlecontrolplane": map[string]any{"include": []any{"/var/log/a"}},
			"filelog/custom":              map[string]any{"include": []any{"/var/log/b"}},
		},
		"service": map[string]any{
			"extensions": []any{"google_client_auth/default_gcp_destination"},
			"pipelines": map[string]any{
				"logs/googlecontrolplane": map[string]any{
					"receivers": []any{"file_log/googlecontrolplane", "filelog/custom"},
				},
			},
		},
	})

	require.NoError(t, conv.Convert(context.Background(), conf))
	assert.Equal(t, "unnamed-canonical", conf.Get("extensions::google_client_auth::project"))
	assert.Equal(t, "unnamed-alias", conf.Get("extensions::googleclientauth::project"))
	assert.True(t, conf.IsSet("receivers::filelog/custom"))
	assert.Equal(t, []any{"file_log/googlecontrolplane", "filelog/custom"}, conf.Get("service::pipelines::logs/googlecontrolplane::receivers"))
	assert.Empty(t, logs.All())
}

func TestConvertRewritesDanglingReferenceWithoutAliasBlock(t *testing.T) {
	core, logs := observer.New(zapcore.WarnLevel)
	conv := newConverter(zap.New(core), func() bool { return true })

	conf := confmap.NewFromStringMap(map[string]any{
		"extensions": map[string]any{
			"google_client_auth/default_gcp_destination": map[string]any{"project": "p"},
		},
		"processors": map[string]any{
			"resource_detection/googlecontrolplane": map[string]any{"timeout": "10s"},
		},
		"exporters": map[string]any{
			"otlp_grpc/staging": map[string]any{
				"auth": map[string]any{"authenticator": "googleclientauth/default_gcp_destination"},
			},
		},
		"service": map[string]any{
			"pipelines": map[string]any{
				"logs/custom": map[string]any{
					"processors": []string{"resourcedetection/googlecontrolplane", "transform/custom"},
				},
			},
		},
	})

	require.NoError(t, conv.Convert(context.Background(), conf))
	assert.Equal(t, "google_client_auth/default_gcp_destination", conf.Get("exporters::otlp_grpc/staging::auth::authenticator"))
	assert.Equal(t, []any{"resource_detection/googlecontrolplane", "transform/custom"}, conf.Get("service::pipelines::logs/custom::processors"))
	assert.Len(t, logs.All(), 2)
}

func TestConvertPreservesEmptyCanonicalMapAndRejectsNonMapAlias(t *testing.T) {
	conv := newConverter(zap.NewNop(), func() bool { return true })

	emptyCanonical := confmap.NewFromStringMap(map[string]any{
		"extensions": map[string]any{
			"google_client_auth/custom": nil,
			"googleclientauth/custom":   map[string]any{"project": "p"},
		},
	})
	require.NoError(t, conv.Convert(context.Background(), emptyCanonical))
	assert.Equal(t, "p", emptyCanonical.Get("extensions::google_client_auth/custom::project"))
	assert.False(t, emptyCanonical.IsSet("extensions::googleclientauth/custom"))

	nonMapAlias := confmap.NewFromStringMap(map[string]any{
		"extensions": map[string]any{
			"google_client_auth/custom": map[string]any{"project": "p"},
			"googleclientauth/custom":   "not-a-map",
		},
	})
	require.Error(t, conv.Convert(context.Background(), nonMapAlias))
}

func TestConvertPreservesDuplicateProcessorsAndIgnoresProcessorAuth(t *testing.T) {
	core, logs := observer.New(zapcore.WarnLevel)
	conv := newConverter(zap.New(core), func() bool { return true })

	conf := confmap.NewFromStringMap(map[string]any{
		"extensions": map[string]any{
			"google_client_auth/default_gcp_destination": map[string]any{"project": "p"},
		},
		"processors": map[string]any{
			"resource_detection/googlecontrolplane": map[string]any{"timeout": "10s"},
			"custom": map[string]any{
				"auth": map[string]any{"authenticator": "googleclientauth/default_gcp_destination"},
			},
		},
		"service": map[string]any{
			"pipelines": map[string]any{
				"logs/custom": map[string]any{
					"processors": []any{
						"resourcedetection/googlecontrolplane",
						"resourcedetection/googlecontrolplane",
					},
				},
			},
		},
	})

	require.NoError(t, conv.Convert(context.Background(), conf))
	assert.Equal(t, []any{
		"resource_detection/googlecontrolplane",
		"resource_detection/googlecontrolplane",
	}, conf.Get("service::pipelines::logs/custom::processors"))
	assert.Equal(t, "googleclientauth/default_gcp_destination", conf.Get("processors::custom::auth::authenticator"))
	assert.Len(t, logs.All(), 2)
}

func TestConvertWithEmptyAliasMapDeletesWithoutOverwritingCanonical(t *testing.T) {
	setMergeAppendGate(t, false)
	core, logs := observer.New(zapcore.WarnLevel)
	conv := newConverter(zap.New(core), func() bool { return true })

	conf := confmap.NewFromStringMap(map[string]any{
		"extensions": map[string]any{
			"google_client_auth/default_gcp_destination": map[string]any{"project": "keep"},
			"googleclientauth/default_gcp_destination":   map[string]any{},
		},
		"service": map[string]any{
			"extensions": []any{
				"google_client_auth/default_gcp_destination",
				"googleclientauth/default_gcp_destination",
			},
		},
	})

	require.NoError(t, conv.Convert(context.Background(), conf))
	assert.Equal(t, "keep", conf.Get("extensions::google_client_auth/default_gcp_destination::project"))
	assert.False(t, conf.IsSet("extensions::googleclientauth/default_gcp_destination"))
	assert.Equal(t, []any{"google_client_auth/default_gcp_destination"}, conf.Get("service::extensions"))
	assert.Len(t, logs.All(), 2)
}

func TestConvertRewritesComponentSpecificAndHTTPCheckAuthenticators(t *testing.T) {
	setMergeAppendGate(t, true)
	core, logs := observer.New(zapcore.WarnLevel)
	conv := newConverter(zap.New(core), func() bool { return true })

	conf := confmap.NewFromStringMap(map[string]any{
		"extensions": map[string]any{
			"google_client_auth/default_gcp_destination": map[string]any{"project": "p"},
			"headers_setter/custom": map[string]any{
				"additional_auth": "googleclientauth/default_gcp_destination",
			},
			"opamp": map[string]any{
				"server": map[string]any{
					"ws":   map[string]any{"auth": "googleclientauth/default_gcp_destination"},
					"http": map[string]any{"auth": "googleclientauth/default_gcp_destination"},
				},
			},
			"other_ext": map[string]any{
				"additional_auth": "googleclientauth/default_gcp_destination",
				"server": map[string]any{
					"ws":   map[string]any{"auth": "googleclientauth/default_gcp_destination"},
					"http": map[string]any{"auth": "googleclientauth/default_gcp_destination"},
				},
			},
		},
		"exporters": map[string]any{
			"googlecloud": map[string]any{
				"authenticator": "googleclientauth/default_gcp_destination",
			},
			"googlecloud/named": map[string]any{
				"authenticator": "googleclientauth/default_gcp_destination",
			},
			"otlp_grpc/other": map[string]any{
				"authenticator": "googleclientauth/default_gcp_destination",
			},
		},
		"receivers": map[string]any{
			"http_check/canonical": map[string]any{
				"targets": []any{
					map[string]any{"endpoint": "https://no-auth.example"},
					map[string]any{
						"endpoint": "https://aliased.example",
						"auth":     map[string]any{"authenticator": "googleclientauth/default_gcp_destination"},
					},
					map[string]any{
						"endpoint": "https://other.example",
						"auth":     map[string]any{"authenticator": "googleclientauth/other"},
					},
				},
			},
			"httpcheck/legacy": map[string]any{
				"targets": []any{
					map[string]any{
						"endpoint": "https://legacy.example",
						"auth":     map[string]any{"authenticator": "googleclientauth/default_gcp_destination"},
					},
				},
			},
			"other_rec": map[string]any{
				"targets": []any{
					map[string]any{
						"auth": map[string]any{"authenticator": "googleclientauth/default_gcp_destination"},
					},
				},
			},
		},
	})

	require.NoError(t, conv.Convert(context.Background(), conf))

	assert.Equal(t, "google_client_auth/default_gcp_destination", conf.Get("extensions::headers_setter/custom::additional_auth"))
	assert.Equal(t, "google_client_auth/default_gcp_destination", conf.Get("extensions::opamp::server::ws::auth"))
	assert.Equal(t, "google_client_auth/default_gcp_destination", conf.Get("extensions::opamp::server::http::auth"))
	assert.Equal(t, "google_client_auth/default_gcp_destination", conf.Get("exporters::googlecloud::authenticator"))
	assert.Equal(t, "google_client_auth/default_gcp_destination", conf.Get("exporters::googlecloud/named::authenticator"))

	// Unrelated component types must not have non-standard fields rewritten.
	assert.Equal(t, "googleclientauth/default_gcp_destination", conf.Get("extensions::other_ext::additional_auth"))
	assert.Equal(t, "googleclientauth/default_gcp_destination", conf.Get("extensions::other_ext::server::ws::auth"))
	assert.Equal(t, "googleclientauth/default_gcp_destination", conf.Get("extensions::other_ext::server::http::auth"))
	assert.Equal(t, "googleclientauth/default_gcp_destination", conf.Get("exporters::otlp_grpc/other::authenticator"))

	canonTargets, ok := conf.Get("receivers::http_check/canonical::targets").([]any)
	require.True(t, ok)
	require.Len(t, canonTargets, 3)
	assert.Nil(t, canonTargets[0].(map[string]any)["auth"])
	assert.Equal(t, "google_client_auth/default_gcp_destination", canonTargets[1].(map[string]any)["auth"].(map[string]any)["authenticator"])
	assert.Equal(t, "googleclientauth/other", canonTargets[2].(map[string]any)["auth"].(map[string]any)["authenticator"])

	legacyTargets, ok := conf.Get("receivers::httpcheck/legacy::targets").([]any)
	require.True(t, ok)
	require.Len(t, legacyTargets, 1)
	assert.Equal(t, "google_client_auth/default_gcp_destination", legacyTargets[0].(map[string]any)["auth"].(map[string]any)["authenticator"])

	otherTargets, ok := conf.Get("receivers::other_rec::targets").([]any)
	require.True(t, ok)
	assert.Equal(t, "googleclientauth/default_gcp_destination", otherTargets[0].(map[string]any)["auth"].(map[string]any)["authenticator"])

	assert.Len(t, logs.All(), 7)
}

func TestNewFactoryTracksControlPlaneActivity(t *testing.T) {
	conv := NewFactory().Create(confmap.ConverterSettings{})
	makeConf := func() *confmap.Conf {
		return confmap.NewFromStringMap(map[string]any{
			"extensions": map[string]any{
				"google_client_auth/default_gcp_destination": map[string]any{"project": ""},
				"googleclientauth/default_gcp_destination":   map[string]any{"project": "p"},
			},
		})
	}

	inactive := makeConf()
	require.NoError(t, conv.Convert(context.Background(), inactive))
	assert.True(t, inactive.IsSet("extensions::googleclientauth/default_gcp_destination"))

	googlepolicy.RegisterProvider()
	t.Cleanup(googlepolicy.UnregisterProvider)

	active := makeConf()
	require.NoError(t, conv.Convert(context.Background(), active))
	assert.Equal(t, "p", active.Get("extensions::google_client_auth/default_gcp_destination::project"))
	assert.False(t, active.IsSet("extensions::googleclientauth/default_gcp_destination"))
}
