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
	"errors"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func resetGlobals() {
	CollectorID = ""
	CollectorName = ""
	getHostname = os.Hostname
	newRandomUUID = defaultRandomUUID
}

func TestGenerateCollectorID_AlreadySet(t *testing.T) {
	resetGlobals()
	defer resetGlobals()

	CollectorID = "existing-id"
	CollectorName = "existing-name"

	err := GenerateCollectorID()
	require.NoError(t, err)
	assert.Equal(t, "existing-id", CollectorID)
	assert.Equal(t, "existing-name", CollectorName)
}

func TestGenerateCollectorID_FromEnv(t *testing.T) {
	resetGlobals()
	defer resetGlobals()

	t.Setenv("COLLECTOR_NAME", "custom-collector")

	err := GenerateCollectorID()
	require.NoError(t, err)
	assert.Equal(t, "custom-collector", CollectorName)

	ns := uuid.MustParse(CollectorUUIDNamespace)
	expectedID := uuid.NewSHA1(ns, []byte("custom-collector")).String()
	assert.Equal(t, expectedID, CollectorID)
}

func TestGenerateCollectorID_FromEnvOverridesLocalhost(t *testing.T) {
	resetGlobals()
	defer resetGlobals()

	getHostname = func() (string, error) { return "localhost", nil }
	t.Setenv("COLLECTOR_NAME", "explicit-override")

	err := GenerateCollectorID()
	require.NoError(t, err)
	assert.Equal(t, "explicit-override", CollectorName)

	ns := uuid.MustParse(CollectorUUIDNamespace)
	expectedID := uuid.NewSHA1(ns, []byte("explicit-override")).String()
	assert.Equal(t, expectedID, CollectorID)
}

func TestGenerateCollectorID_DefaultHostname(t *testing.T) {
	resetGlobals()
	defer resetGlobals()

	pretendHostname := "testhost"
	getHostname = func() (string, error) {
		return pretendHostname, nil
	}
	t.Setenv("COLLECTOR_NAME", "")

	err := GenerateCollectorID()
	require.NoError(t, err)
	assert.Equal(t, pretendHostname, CollectorName)

	ns := uuid.MustParse(CollectorUUIDNamespace)
	expectedID := uuid.NewSHA1(ns, []byte(pretendHostname)).String()
	assert.Equal(t, expectedID, CollectorID)
}

func TestGenerateCollectorID_GetHostnameError(t *testing.T) {
	resetGlobals()
	defer resetGlobals()

	expectedErr := errors.New("failed to get hostname")
	getHostname = func() (string, error) {
		return "", expectedErr
	}
	t.Setenv("COLLECTOR_NAME", "")

	err := GenerateCollectorID()
	require.ErrorIs(t, err, ErrFailedToGenerateCollectorID)
	require.ErrorIs(t, err, expectedErr)
	assert.Empty(t, CollectorID)
	assert.Empty(t, CollectorName)
}

func TestGenerateCollectorID_DegenerateHostnameFallsBackToRandomUUID(t *testing.T) {
	ns := uuid.MustParse(CollectorUUIDNamespace)
	localhostID := uuid.NewSHA1(ns, []byte("localhost")).String()
	emptyID := uuid.NewSHA1(ns, []byte("")).String()

	for _, hostname := range []string{
		"",
		"   ",
		"localhost",
		"LOCALHOST",
		"localhost.",
		"localhost.localdomain",
		"LOCALHOST.LOCALDOMAIN.",
	} {
		t.Run("hostname="+hostname, func(t *testing.T) {
			resetGlobals()
			defer resetGlobals()

			getHostname = func() (string, error) { return hostname, nil }
			t.Setenv("COLLECTOR_NAME", "")

			require.NoError(t, GenerateCollectorID())
			firstID := CollectorID
			parsedFirst, err := uuid.Parse(firstID)
			require.NoError(t, err)
			assert.Equal(t, uuid.Version(4), parsedFirst.Version())
			assert.Equal(t, firstID, CollectorName)
			assert.NotEqual(t, localhostID, firstID)
			assert.NotEqual(t, emptyID, firstID)

			// Calling again in the same process preserves the generated ID.
			require.NoError(t, GenerateCollectorID())
			assert.Equal(t, firstID, CollectorID)

			// A second process with the same degenerate hostname gets a distinct ID.
			CollectorID = ""
			CollectorName = ""
			require.NoError(t, GenerateCollectorID())
			secondID := CollectorID
			parsedSecond, err := uuid.Parse(secondID)
			require.NoError(t, err)
			assert.Equal(t, uuid.Version(4), parsedSecond.Version())
			assert.NotEqual(t, firstID, secondID)
		})
	}
}

func TestGenerateCollectorID_RandomUUIDError(t *testing.T) {
	resetGlobals()
	defer resetGlobals()

	expectedErr := errors.New("entropy source failed")
	getHostname = func() (string, error) { return "localhost", nil }
	newRandomUUID = func() (string, error) { return "", expectedErr }
	t.Setenv("COLLECTOR_NAME", "")

	err := GenerateCollectorID()
	require.ErrorIs(t, err, ErrFailedToGenerateCollectorID)
	require.ErrorIs(t, err, expectedErr)
	assert.Empty(t, CollectorID)
	assert.Empty(t, CollectorName)
}

func TestRetrieve_LocalhostDistinctCollectorID(t *testing.T) {
	resetGlobals()
	defer resetGlobals()

	t.Setenv("COLLECTOR_NAME", "")
	t.Setenv("FLEET_ID", "test-fleet")
	getHostname = func() (string, error) { return "localhost", nil }

	ns := uuid.MustParse(CollectorUUIDNamespace)
	localhostID := uuid.NewSHA1(ns, []byte("localhost")).String()

	retrieveInstanceID := func() string {
		t.Helper()
		p := createProvider()
		t.Cleanup(func() {
			assert.NoError(t, p.Shutdown(context.Background()))
		})

		ret, err := p.Retrieve(context.Background(), "googlecontrolplane:component:my-config", nil)
		require.NoError(t, err)
		conf, err := ret.AsConf()
		require.NoError(t, err)

		attrs, ok := conf.Get("service::telemetry::resource::attributes").([]any)
		require.True(t, ok)
		for _, raw := range attrs {
			attr, ok := raw.(map[string]any)
			if ok && attr["name"] == "service.instance.id" {
				id, _ := attr["value"].(string)
				return id
			}
		}
		return ""
	}

	firstID := retrieveInstanceID()
	require.NotEmpty(t, firstID)
	assert.NotEqual(t, localhostID, firstID)

	// Simulate a second concurrent instance on a host returning "localhost".
	CollectorID = ""
	CollectorName = ""
	secondID := retrieveInstanceID()
	require.NotEmpty(t, secondID)
	assert.NotEqual(t, localhostID, secondID)
	assert.NotEqual(t, firstID, secondID)
}
