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

package filelogsource

import (
	"context"
	"testing"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/confmap"
	"google.golang.org/protobuf/proto"
)

func TestPolicyValidation_ValidLinuxPaths(t *testing.T) {
	validPaths := [][]string{
		{"/var/log/**/*.log"},
		{"/var/log/messages"},
		{"/var/log/**"},
		{"/opt/google/logs/*.log"},
		{"/srv/web/logs/**/*.log"},
		{"/var/log/syslog", "/opt/app/logs/server.log"},
		{"/var/log/app.log", "/var/log/App.log"},
		{"/var/log/app$log.txt"},
	}

	for _, paths := range validPaths {
		t.Run(paths[0], func(t *testing.T) {
			pb := &policyv1.FileLogSourcePolicy{
				Id:            "valid-policy",
				IncludedPaths: paths,
			}
			policy, err := NewPolicyFromProto(pb)
			require.NoError(t, err)
			require.NotNil(t, policy)
			assert.NoError(t, policy.Validate())
		})
	}
}

func TestPolicyValidation_ValidWindowsPaths(t *testing.T) {
	validPaths := [][]string{
		{`C:\ProgramData\MyApp\logs\app.log`},
		{`C:/ProgramData/MyApp/logs/app.log`},
		{`D:\ProgramData\MyApp\logs\*.log`},
		{`C:\inetpub\logs\LogFiles\**\*.log`},
		{`C:/inetpub/logs/LogFiles/**/*.log`},
	}

	for _, paths := range validPaths {
		t.Run(paths[0], func(t *testing.T) {
			pb := &policyv1.FileLogSourcePolicy{
				Id:            "windows-policy",
				IncludedPaths: paths,
			}
			policy, err := NewPolicyFromProto(pb)
			require.NoError(t, err)
			require.NotNil(t, policy)
			assert.NoError(t, policy.Validate())
		})
	}
}

func TestPolicyValidation_IntraPolicyDeduplication(t *testing.T) {
	t.Run("deduplicates duplicate linux paths preserving first-seen order", func(t *testing.T) {
		pb := &policyv1.FileLogSourcePolicy{
			Id: "dedupe-linux",
			IncludedPaths: []string{
				"/var/log/b.log",
				"/var/log/a.log",
				"/var/log/b.log",
				"/var/log/c.log",
				"/var/log/a.log",
			},
		}
		policy, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.Equal(t, []string{
			"/var/log/b.log",
			"/var/log/a.log",
			"/var/log/c.log",
		}, policy.IncludedPaths())

		conf, err := policy.Evaluate(context.Background())
		require.NoError(t, err)
		sub, err := conf.Sub("receivers::file_log/googlecontrolplane")
		require.NoError(t, err)
		assert.Equal(t, []string{
			"/var/log/b.log",
			"/var/log/a.log",
			"/var/log/c.log",
		}, sub.ToStringMap()["include"])
	})

	t.Run("deduplicates case-insensitive and separator-mixed windows paths preserving first-seen casing", func(t *testing.T) {
		pb := &policyv1.FileLogSourcePolicy{
			Id: "dedupe-windows",
			IncludedPaths: []string{
				`C:\ProgramData\MyApp\logs\app.log`,
				`c:\programdata\myapp\logs\app.log`,
				`C:/ProgramData/MyApp/logs/app.log`,
				`C:\inetpub\logs\LogFiles\app.log`,
				`C:/inetpub/logs/logfiles/app.log`,
			},
		}
		policy, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.Equal(t, []string{
			"C:/ProgramData/MyApp/logs/app.log",
			"C:/inetpub/logs/LogFiles/app.log",
		}, policy.IncludedPaths())
	})

	t.Run("deduplicates windows paths preserving lowercase first-seen casing", func(t *testing.T) {
		pb := &policyv1.FileLogSourcePolicy{
			Id: "dedupe-windows-lower-first",
			IncludedPaths: []string{
				`c:\programdata\myapp\logs\app.log`,
				`C:\ProgramData\MyApp\logs\app.log`,
			},
		}
		policy, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.Equal(t, []string{
			"c:/programdata/myapp/logs/app.log",
		}, policy.IncludedPaths())
	})

	t.Run("does not deduplicate linux paths that differ only in case", func(t *testing.T) {
		pb := &policyv1.FileLogSourcePolicy{
			Id: "case-sensitive-linux",
			IncludedPaths: []string{
				"/var/log/App.log",
				"/var/log/app.log",
			},
		}
		policy, err := NewPolicyFromProto(pb)
		require.NoError(t, err)
		assert.Equal(t, []string{
			"/var/log/App.log",
			"/var/log/app.log",
		}, policy.IncludedPaths())
	})
}

func TestPolicyValidation_InvalidPaths(t *testing.T) {
	testCases := []struct {
		name        string
		id          string
		include     []string
		expectedErr error
	}{
		{
			name:        "empty id",
			id:          "",
			include:     []string{"/var/log/app.log"},
			expectedErr: ErrMissingID,
		},
		{
			name:        "empty include slice",
			id:          "test-policy",
			include:     []string{},
			expectedErr: ErrMissingInclude,
		},
		{
			name:        "empty include pattern",
			id:          "test-policy",
			include:     []string{""},
			expectedErr: ErrEmptyIncludePattern,
		},
		{
			name:        "whitespace-only include pattern",
			id:          "test-policy",
			include:     []string{"   "},
			expectedErr: ErrEmptyIncludePattern,
		},
		{
			name:        "invalid glob character class",
			id:          "test-policy",
			include:     []string{"/var/log/[a-z]*.log"},
			expectedErr: ErrInvalidGlobPattern,
		},
		{
			name:        "invalid glob unclosed bracket",
			id:          "test-policy",
			include:     []string{"/var/log/[a-z"},
			expectedErr: ErrInvalidGlobPattern,
		},
		{
			name:        "invalid glob brace alternation",
			id:          "test-policy",
			include:     []string{"/var/log/{app,web}/*.log"},
			expectedErr: ErrInvalidGlobPattern,
		},
		{
			name:        "invalid glob unclosed brace",
			id:          "test-policy",
			include:     []string{"/var/log/{app,web"},
			expectedErr: ErrInvalidGlobPattern,
		},
		{
			name:        "invalid glob unmatched closing brace",
			id:          "test-policy",
			include:     []string{"/var/log/}app"},
			expectedErr: ErrInvalidGlobPattern,
		},
		{
			name:        "invalid glob posix backslash escape",
			id:          "test-policy",
			include:     []string{`/var/log/app\[1\].log`},
			expectedErr: ErrInvalidGlobPattern,
		},
		{
			name:        "invalid glob windows character class",
			id:          "test-policy",
			include:     []string{`C:\ProgramData\MyApp\logs\[a-z].log`},
			expectedErr: ErrInvalidGlobPattern,
		},
		{
			name:        "invalid glob windows unclosed bracket",
			id:          "test-policy",
			include:     []string{`C:\ProgramData\MyApp\logs\[a-z`},
			expectedErr: ErrInvalidGlobPattern,
		},
		{
			name:        "invalid glob windows brace alternation",
			id:          "test-policy",
			include:     []string{`C:\ProgramData\MyApp\logs\{app,web}.log`},
			expectedErr: ErrInvalidGlobPattern,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			pb := &policyv1.FileLogSourcePolicy{
				Id:            tc.id,
				IncludedPaths: tc.include,
			}
			policy, err := NewPolicyFromProto(pb)
			require.Error(t, err)
			assert.Nil(t, policy)
			assert.ErrorIs(t, err, tc.expectedErr)
		})
	}
}

func TestPolicy_Metadata(t *testing.T) {
	pb := &policyv1.FileLogSourcePolicy{
		Id:            "test-log-source",
		IncludedPaths: []string{"/var/log/test.log"},
	}
	p, err := NewPolicyFromProto(pb)
	require.NoError(t, err)

	assert.Equal(t, "test-log-source", p.PolicyName())
	assert.Equal(t, PolicyType, p.PolicyType())
	assert.Equal(t, googlepolicy.PolicyClassSource, p.PolicyClass())
	assert.Equal(t, []string{"/var/log/test.log"}, p.IncludedPaths())

	// Exclude patterns and immutability check.
	assert.Equal(t, []string{
		"**/*.[gG][zZ]",
		"**/*.[bB][zZ]2",
		"**/*.[xX][zZ]",
		"**/*.[zZ][sS][tT]",
		"**/*.[zZ][iI][pP]",
		"**/*.[tT][gG][zZ]",
		"**/*.[tT][bB][zZ]2",
		"**/*.[tT][xX][zZ]",
		"**/*.[tT][zZ][sS][tT]",
		"**/*.[tT][aA][rR]",
	}, DefaultExcludePatterns())
	patterns := DefaultExcludePatterns()
	patterns[0] = "mutated"
	assert.NotEqual(t, patterns[0], DefaultExcludePatterns()[0])

	// Defensive zero-value checks.
	empty := &Policy{}
	assert.Equal(t, "", empty.PolicyName())
	assert.Nil(t, empty.IncludedPaths())
	assert.ErrorIs(t, empty.Validate(), ErrNilProto)
	_, err = NewPolicyFromProto(nil)
	assert.ErrorIs(t, err, ErrNilProto)
}

func TestPolicy_Evaluate(t *testing.T) {
	pb := &policyv1.FileLogSourcePolicy{
		Id:            "projects/123/locations/global/policySets/ps1/policies/app-logs",
		IncludedPaths: []string{"/var/log/app/*.log"},
	}
	policy, err := NewPolicyFromProto(pb)
	require.NoError(t, err)

	conf, err := policy.Evaluate(context.Background())
	require.NoError(t, err)
	require.NotNil(t, conf)

	expectedKey := "receivers::file_log/googlecontrolplane"
	require.True(t, conf.IsSet(expectedKey))

	sub, err := conf.Sub(expectedKey)
	require.NoError(t, err)
	cfgMap := sub.ToStringMap()

	assert.Equal(t, []string{"/var/log/app/*.log"}, cfgMap["include"])
	assert.Equal(t, []string{
		"**/*.[gG][zZ]",
		"**/*.[bB][zZ]2",
		"**/*.[xX][zZ]",
		"**/*.[zZ][sS][tT]",
		"**/*.[zZ][iI][pP]",
		"**/*.[tT][gG][zZ]",
		"**/*.[tT][bB][zZ]2",
		"**/*.[tT][xX][zZ]",
		"**/*.[tT][zZ][sS][tT]",
		"**/*.[tT][aA][rR]",
	}, cfgMap["exclude"])
	assert.Equal(t, true, cfgMap["include_file_path"])
	assert.Equal(t, googlepolicy.StorageExtensionID.String(), cfgMap["storage"])
	assert.Equal(t, map[string]any{"enabled": true}, cfgMap["retry_on_failure"])

	// Validate error on invalid internal proto.
	invalidPolicy := &Policy{
		proto: &policyv1.FileLogSourcePolicy{
			Id: "",
		},
	}
	_, err = invalidPolicy.Evaluate(context.Background())
	assert.Error(t, err)
}

func TestPolicy_Evaluate_WindowsNormalization(t *testing.T) {
	pb := &policyv1.FileLogSourcePolicy{
		Id: "win-logs",
		IncludedPaths: []string{
			`C:\ProgramData\MyApp\logs\*.log`,
			`C:\Program Files\MyApp\ExactCamel.txt`,
			`C:\inetpub\logs\LogFiles\W3SVC1\*.log`,
		},
	}
	policy, err := NewPolicyFromProto(pb)
	require.NoError(t, err)

	conf, err := policy.Evaluate(context.Background())
	require.NoError(t, err)
	require.NotNil(t, conf)

	sub, err := conf.Sub("receivers::file_log/googlecontrolplane")
	require.NoError(t, err)
	cfgMap := sub.ToStringMap()

	assert.Equal(t, []string{
		`C:/ProgramData/MyApp/logs/*.log`,
		`C:/Program Files/MyApp/ExactCamel.txt`,
		`C:/inetpub/logs/LogFiles/W3SVC1/*.log`,
	}, cfgMap["include"])
	assert.Equal(t, googlepolicy.StorageExtensionID.String(), cfgMap["storage"])
}

func TestPolicy_ReceiverIDs(t *testing.T) {
	pb := &policyv1.FileLogSourcePolicy{
		Id:            "nginx-logs",
		IncludedPaths: []string{"/var/log/nginx/*.log"},
	}
	policy, err := NewPolicyFromProto(pb)
	require.NoError(t, err)

	assert.Equal(t, []component.ID{component.MustNewIDWithName("file_log", "googlecontrolplane")}, policy.LogReceiverIDs())
	assert.Nil(t, policy.MetricReceiverIDs())
	assert.Nil(t, policy.TraceReceiverIDs())
}

func TestMerge_NilAndEmpty(t *testing.T) {
	merged, err := Merge()
	require.NoError(t, err)
	assert.Nil(t, merged)

	merged, err = Merge([]*Policy{}...)
	require.NoError(t, err)
	assert.Nil(t, merged)

	merged, err = Merge(nil)
	assert.ErrorIs(t, err, ErrNilProto)
	assert.Nil(t, merged)
}

func TestMerge_SinglePolicy(t *testing.T) {
	p, err := NewPolicyFromProto(&policyv1.FileLogSourcePolicy{
		Id:            "single-policy",
		IncludedPaths: []string{"/var/log/single/*.log"},
	})
	require.NoError(t, err)

	merged, err := Merge(p)
	require.NoError(t, err)
	assert.Equal(t, p, merged)
	assert.Equal(t, "single-policy", merged.PolicyName())
	assert.Equal(t, []string{"/var/log/single/*.log"}, merged.IncludedPaths())
}

func TestMerge_MultiplePolicies_DeduplicatedAndSorted(t *testing.T) {
	p1, err := NewPolicyFromProto(&policyv1.FileLogSourcePolicy{
		Id:            "policy-1",
		IncludedPaths: []string{"/var/log/syslog", "/var/log/nginx/*.log"},
	})
	require.NoError(t, err)

	p2, err := NewPolicyFromProto(&policyv1.FileLogSourcePolicy{
		Id:            "policy-2",
		IncludedPaths: []string{"/var/log/nginx/*.log", "/var/log/auth.log"},
	})
	require.NoError(t, err)

	p3, err := NewPolicyFromProto(&policyv1.FileLogSourcePolicy{
		Id:            "policy-3",
		IncludedPaths: []string{"/opt/app/logs/*.log", "/var/log/syslog"},
	})
	require.NoError(t, err)

	merged, err := Merge(p1, p2, p3)
	require.NoError(t, err)
	require.NotNil(t, merged)

	assert.Equal(t, "filelog_consolidated", merged.PolicyName())
	assert.Equal(t, []string{
		"/opt/app/logs/*.log",
		"/var/log/auth.log",
		"/var/log/nginx/*.log",
		"/var/log/syslog",
	}, merged.IncludedPaths())

	// Verify merged policy evaluation uses namespaced receiverID.
	conf, err := merged.Evaluate(context.Background())
	require.NoError(t, err)
	assert.True(t, conf.IsSet("receivers::file_log/googlecontrolplane"))

	sub, err := conf.Sub("receivers::file_log/googlecontrolplane")
	require.NoError(t, err)
	assert.Equal(t, []string{
		"/opt/app/logs/*.log",
		"/var/log/auth.log",
		"/var/log/nginx/*.log",
		"/var/log/syslog",
	}, sub.ToStringMap()["include"])
}

func TestMerge_MultiplePolicies_WindowsCaseInsensitiveDeduplication(t *testing.T) {
	p1, err := NewPolicyFromProto(&policyv1.FileLogSourcePolicy{
		Id:            "win-1",
		IncludedPaths: []string{`C:\ProgramData\App\logs\app.log`},
	})
	require.NoError(t, err)

	p2, err := NewPolicyFromProto(&policyv1.FileLogSourcePolicy{
		Id:            "win-2",
		IncludedPaths: []string{`c:/programdata/app/logs/app.log`},
	})
	require.NoError(t, err)

	merged, err := Merge(p1, p2)
	require.NoError(t, err)
	require.NotNil(t, merged)
	assert.Len(t, merged.IncludedPaths(), 1)
	assert.Equal(t, `C:/ProgramData/App/logs/app.log`, merged.IncludedPaths()[0])

	conf, err := merged.Evaluate(context.Background())
	require.NoError(t, err)
	sub, err := conf.Sub("receivers::file_log/googlecontrolplane")
	require.NoError(t, err)
	assert.Equal(t, []string{`C:/ProgramData/App/logs/app.log`}, sub.ToStringMap()["include"])
	assert.Equal(t, googlepolicy.StorageExtensionID.String(), sub.ToStringMap()["storage"])

	// Reversing policy order preserves the first-seen casing from p2.
	reversed, err := Merge(p2, p1)
	require.NoError(t, err)
	require.NotNil(t, reversed)
	assert.Equal(t, []string{`c:/programdata/app/logs/app.log`}, reversed.IncludedPaths())

	// Consolidate preserves receiver casing first even when self is omitted from the slice.
	consolidated, err := p1.Consolidate([]googlepolicy.SourcePolicy{p2})
	require.NoError(t, err)
	require.NotNil(t, consolidated)
	assert.Equal(t, []string{`C:/ProgramData/App/logs/app.log`}, consolidated.(interface{ IncludedPaths() []string }).IncludedPaths())

	// Distinct mixed-case Windows paths across policies preserve casing and stay sorted.
	p3, err := NewPolicyFromProto(&policyv1.FileLogSourcePolicy{
		Id:            "win-3",
		IncludedPaths: []string{`C:\inetpub\logs\LogFiles\W3SVC1\*.log`},
	})
	require.NoError(t, err)
	mergedMulti, err := Merge(p3, p1)
	require.NoError(t, err)
	assert.Equal(t, []string{
		`C:/ProgramData/App/logs/app.log`,
		`C:/inetpub/logs/LogFiles/W3SVC1/*.log`,
	}, mergedMulti.IncludedPaths())
}

func TestMerge_FailsFastOnInvalidPolicy(t *testing.T) {
	valid, err := NewPolicyFromProto(&policyv1.FileLogSourcePolicy{
		Id:            "valid",
		IncludedPaths: []string{"/var/log/valid.log"},
	})
	require.NoError(t, err)

	invalid := &Policy{
		proto: &policyv1.FileLogSourcePolicy{
			Id:            "invalid",
			IncludedPaths: []string{"/var/log/[unclosed"},
		},
	}

	merged, err := Merge(valid, invalid)
	assert.ErrorIs(t, err, ErrInvalidGlobPattern)
	assert.Nil(t, merged)

	merged, err = Merge(valid, nil)
	assert.ErrorIs(t, err, ErrNilProto)
	assert.Nil(t, merged)
}

func TestConsolidate(t *testing.T) {
	p1, err := NewPolicyFromProto(&policyv1.FileLogSourcePolicy{
		Id:            "p1",
		IncludedPaths: []string{"/var/log/a.log", "/var/log/shared.log"},
	})
	require.NoError(t, err)

	p2, err := NewPolicyFromProto(&policyv1.FileLogSourcePolicy{
		Id:            "p2",
		IncludedPaths: []string{"/var/log/b.log", "/var/log/shared.log"},
	})
	require.NoError(t, err)

	p3, err := NewPolicyFromProto(&policyv1.FileLogSourcePolicy{
		Id:            "p3",
		IncludedPaths: []string{"/opt/app/logs/*.log"},
	})
	require.NoError(t, err)

	// Consolidate empty slice returns receiver policy
	merged, err := p1.Consolidate(nil)
	require.NoError(t, err)
	assert.Same(t, p1, merged)

	merged, err = p1.Consolidate([]googlepolicy.SourcePolicy{})
	require.NoError(t, err)
	assert.Same(t, p1, merged)

	// Consolidate single
	merged, err = p1.Consolidate([]googlepolicy.SourcePolicy{p1})
	require.NoError(t, err)
	assert.Equal(t, p1, merged)

	// Consolidate with receiver self-inclusion: passing only p2 still includes receiver p1
	merged, err = p1.Consolidate([]googlepolicy.SourcePolicy{p2})
	require.NoError(t, err)
	require.NotNil(t, merged)
	assert.Equal(t, "filelog_consolidated", merged.PolicyName())
	assert.Equal(t, []string{
		"/var/log/a.log",
		"/var/log/b.log",
		"/var/log/shared.log",
	}, merged.(interface{ IncludedPaths() []string }).IncludedPaths())

	// Consolidate multiple with deduplication and set-union merging
	merged, err = p1.Consolidate([]googlepolicy.SourcePolicy{p1, p2, p3})
	require.NoError(t, err)
	require.NotNil(t, merged)
	assert.Equal(t, "filelog_consolidated", merged.PolicyName())
	assert.Equal(t, []string{
		"/opt/app/logs/*.log",
		"/var/log/a.log",
		"/var/log/b.log",
		"/var/log/shared.log",
	}, merged.(interface{ IncludedPaths() []string }).IncludedPaths())

	// Consolidate with nil receiver methods and typed-nil policy
	var nilReceiver *Policy
	assert.Equal(t, "", nilReceiver.PolicyName())
	assert.ErrorIs(t, nilReceiver.Validate(), ErrNilProto)
	assert.Nil(t, nilReceiver.IncludedPaths())
	_, err = nilReceiver.Consolidate(nil)
	require.ErrorIs(t, err, ErrNilProto)

	var typedNilPolicy *Policy
	_, err = p1.Consolidate([]googlepolicy.SourcePolicy{typedNilPolicy})
	require.ErrorIs(t, err, ErrNilProto)

	// Consolidate with invalid receiver returns validation error
	badReceiver := &Policy{proto: &policyv1.FileLogSourcePolicy{Id: ""}}
	_, err = badReceiver.Consolidate(nil)
	require.ErrorIs(t, err, ErrMissingID)

	// Consolidate with invalid policy in slice returns error
	badPolicy := &Policy{proto: &policyv1.FileLogSourcePolicy{Id: ""}}
	_, err = p1.Consolidate([]googlepolicy.SourcePolicy{badPolicy})
	require.Error(t, err)

	// Consolidate with foreign policy type returns error
	mockForeign := &mockForeignSourcePolicy{name: "foreign"}
	_, err = p1.Consolidate([]googlepolicy.SourcePolicy{mockForeign})
	require.Error(t, err)
}

type mockForeignSourcePolicy struct {
	name string
}

func (m *mockForeignSourcePolicy) PolicyName() string { return m.name }
func (m *mockForeignSourcePolicy) PolicyType() string { return "mock_foreign" }
func (m *mockForeignSourcePolicy) PolicyClass() googlepolicy.PolicyClass {
	return googlepolicy.PolicyClassSource
}
func (m *mockForeignSourcePolicy) Validate() error { return nil }
func (m *mockForeignSourcePolicy) Evaluate(_ context.Context) (*confmap.Conf, error) {
	return confmap.New(), nil
}
func (m *mockForeignSourcePolicy) LogReceiverIDs() []component.ID    { return nil }
func (m *mockForeignSourcePolicy) MetricReceiverIDs() []component.ID { return nil }
func (m *mockForeignSourcePolicy) TraceReceiverIDs() []component.ID  { return nil }

func TestDriver_WireProtoAndMapLoading(t *testing.T) {
	pb := &policyv1.FileLogSourcePolicy{
		Id:            "wire-log-source",
		IncludedPaths: []string{"/var/log/**/*.log"},
	}

	// 1. Loading via MakePolicySetFromProtos (wire proto delivery path).
	psFromProto, err := googlepolicy.MakePolicySetFromProtos("test-policy-set", "rev1", []proto.Message{pb})
	require.NoError(t, err)
	require.Len(t, psFromProto.Policies, 1)

	entry := psFromProto.Policies["wire-log-source"]
	require.NotNil(t, entry)
	assert.Equal(t, PolicyType, entry.PolicyObj.PolicyType())
	assert.Equal(t, googlepolicy.PolicyClassSource, entry.PolicyObj.PolicyClass())

	// 2. Loading via MakePolicySet (authored map delivery path).
	rawConfig := []map[string]any{
		{
			"type":           PolicyType,
			"id":             "authored-log-source",
			"included_paths": []any{"/opt/services/logs/*.log"},
		},
	}
	psFromMap, err := googlepolicy.MakePolicySet("rev2", rawConfig)
	require.NoError(t, err)
	require.Len(t, psFromMap.Policies, 1)

	mapEntry := psFromMap.Policies["authored-log-source"]
	require.NotNil(t, mapEntry)
	assert.Equal(t, PolicyType, mapEntry.PolicyObj.PolicyType())
	assert.Equal(t, googlepolicy.PolicyClassSource, mapEntry.PolicyObj.PolicyClass())
	srcPolicy, ok := mapEntry.PolicyObj.(*Policy)
	require.True(t, ok)
	assert.Equal(t, []string{"/opt/services/logs/*.log"}, srcPolicy.IncludedPaths())
	assert.True(t, proto.Equal(&policyv1.FileLogSourcePolicy{
		Id:            "authored-log-source",
		IncludedPaths: []string{"/opt/services/logs/*.log"},
	}, srcPolicy.Proto()))

	// 3. Identical duplicate source policies deduplicate as a no-op; conflicting ones are rejected.
	psDup, err := googlepolicy.MakePolicySet("rev-dup", []map[string]any{rawConfig[0], rawConfig[0]})
	require.NoError(t, err)
	assert.Len(t, psDup.Policies, 1)

	psConflict, err := googlepolicy.MakePolicySet("rev-conflict", []map[string]any{
		rawConfig[0],
		{
			"type":           PolicyType,
			"id":             "authored-log-source",
			"included_paths": []any{"/var/log/different/*.log"},
		},
	})
	require.ErrorIs(t, err, googlepolicy.ErrDuplicatePolicyID)
	assert.Empty(t, psConflict.Policies)

	// 4. Duplicate policy IDs with separator-only Windows differences deduplicate,
	// while casing differences conflict because emitted log.file.path casing differs.
	psWinSepDup, err := googlepolicy.MakePolicySetFromProtos("test-policy-set", "rev-win-sep-dup", []proto.Message{
		&policyv1.FileLogSourcePolicy{Id: "win-dup", IncludedPaths: []string{`C:\ProgramData\App\*.log`}},
		&policyv1.FileLogSourcePolicy{Id: "win-dup", IncludedPaths: []string{`C:/ProgramData/App/*.log`}},
	})
	require.NoError(t, err)
	assert.Len(t, psWinSepDup.Policies, 1)

	psWinCaseConflict, err := googlepolicy.MakePolicySetFromProtos("test-policy-set", "rev-win-case-conflict", []proto.Message{
		&policyv1.FileLogSourcePolicy{Id: "win-dup", IncludedPaths: []string{`C:\ProgramData\App\*.log`}},
		&policyv1.FileLogSourcePolicy{Id: "win-dup", IncludedPaths: []string{`C:\programdata\app\*.log`}},
	})
	require.ErrorIs(t, err, googlepolicy.ErrDuplicatePolicyID)
	assert.Empty(t, psWinCaseConflict.Policies)
}

func TestPolicyValidation_CustomApplicationPaths(t *testing.T) {
	t.Run("linux custom application paths", func(t *testing.T) {
		customLinuxPaths := []string{
			"/var/tmp/app/*.log",
			"/tmp/app.log",
			"/home/user/app.log",
			"/opt/my-app/data/*.log",
			"/srv/custom/service.log",
			"/etc/app.log",
		}
		for _, p := range customLinuxPaths {
			pb := &policyv1.FileLogSourcePolicy{
				Id:            "custom-app-policy",
				IncludedPaths: []string{p},
			}
			pol, err := NewPolicyFromProto(pb)
			require.NoError(t, err, "path %q should be accepted", p)
			assert.NoError(t, pol.Validate())
		}
	})

	t.Run("windows custom application paths", func(t *testing.T) {
		customWindowsPaths := []string{
			`C:\custom\app\logs\*.log`,
			`D:\Data\logs\app.log`,
			`C:\Program Files\App\logs\*.log`,
		}
		for _, p := range customWindowsPaths {
			pb := &policyv1.FileLogSourcePolicy{
				Id:            "custom-win-policy",
				IncludedPaths: []string{p},
			}
			pol, err := NewPolicyFromProto(pb)
			require.NoError(t, err, "path %q should be accepted", p)
			assert.NoError(t, pol.Validate())
		}
	})
}
