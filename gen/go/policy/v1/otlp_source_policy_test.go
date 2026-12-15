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

package policyv1_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
)

func TestOtlpSourcePolicy_Serialization(t *testing.T) {
	policy := &policyv1.OtlpSourcePolicy{
		Id: "enable-local-otlp",
	}

	// Verify Any packaging.
	anyPolicy, err := anypb.New(policy)
	require.NoError(t, err)
	assert.Equal(t, "type.googleapis.com/google.telemetry.policy.v1.OtlpSourcePolicy", anyPolicy.GetTypeUrl())

	unpacked, err := anyPolicy.UnmarshalNew()
	require.NoError(t, err)
	assert.True(t, proto.Equal(policy, unpacked))

	// Round-trip wire serialization.
	data, err := proto.Marshal(policy)
	require.NoError(t, err)

	unmarshaled := &policyv1.OtlpSourcePolicy{}
	require.NoError(t, proto.Unmarshal(data, unmarshaled))

	assert.True(t, proto.Equal(policy, unmarshaled))
	assert.Equal(t, "enable-local-otlp", unmarshaled.GetId())
}

func TestOtlpSourcePolicy_JSONSerialization(t *testing.T) {
	policy := &policyv1.OtlpSourcePolicy{
		Id: "enable-local-otlp",
	}

	// ProtoJSON marshal and unmarshal round-trip.
	jsonData, err := protojson.Marshal(policy)
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"enable-local-otlp"}`, string(jsonData))

	unmarshaled := &policyv1.OtlpSourcePolicy{}
	require.NoError(t, protojson.Unmarshal(jsonData, unmarshaled))
	assert.True(t, proto.Equal(policy, unmarshaled))
	assert.Equal(t, "enable-local-otlp", unmarshaled.GetId())

	// Explicit raw JSON wire key unmarshal.
	rawJSON := []byte(`{"id": "local-otlp"}`)
	fromRaw := &policyv1.OtlpSourcePolicy{}
	require.NoError(t, protojson.Unmarshal(rawJSON, fromRaw))
	assert.Equal(t, "local-otlp", fromRaw.GetId())

	// Empty / default message round-trip.
	emptyJSON := []byte(`{}`)
	emptyPolicy := &policyv1.OtlpSourcePolicy{}
	require.NoError(t, protojson.Unmarshal(emptyJSON, emptyPolicy))
	assert.Empty(t, emptyPolicy.GetId())
}
