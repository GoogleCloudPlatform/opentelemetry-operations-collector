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

package googlepolicy

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"testing"
	"time"

	discoveryv3 "github.com/envoyproxy/go-control-plane/envoy/service/discovery/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
	xdsv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/xds/v1"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/internal/xds/clients/xdsclient"
)

type fakeGCEMetadata struct {
	onGCE            bool
	projectID        string
	numericProjectID string
	zone             string
	zoneErr          error
}

func (f fakeGCEMetadata) OnGCE() bool                               { return f.onGCE }
func (f fakeGCEMetadata) ProjectID(context.Context) (string, error) { return f.projectID, nil }
func (f fakeGCEMetadata) NumericProjectID(context.Context) (string, error) {
	return f.numericProjectID, nil
}
func (f fakeGCEMetadata) Zone(context.Context) (string, error) { return f.zone, f.zoneErr }

func init() {
	// Disable live GCE metadata queries by default so unit and stream tests are
	// hermetic even when executed on a GCE VM.
	defaultGCEMetadata = fakeGCEMetadata{}
}

// testRegion is the region passed by tests that do not exercise region resolution.
const testRegion = "us-west1"

func withGCEMetadata(t *testing.T, meta gceMetadata) {
	t.Helper()
	prev := defaultGCEMetadata
	defaultGCEMetadata = meta
	t.Cleanup(func() { defaultGCEMetadata = prev })
}

func clearXDSResolutionEnv(t *testing.T) {
	t.Helper()
	t.Setenv("FLEET_ID", "")
	t.Setenv("GOOGLE_CLOUD_PROJECT_NUMBER", "")
	t.Setenv("PROJECT_NUMBER", "")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	t.Setenv("CLOUD_REGION", "")
	t.Setenv("GOOGLE_CLOUD_REGION", "")
}

func TestNewXDSPolicyManager_Validation(t *testing.T) {
	clearXDSResolutionEnv(t)
	logger := zap.NewNop()

	mustParse := func(rawURI string) *url.URL {
		t.Helper()
		u, err := url.Parse(rawURI)
		require.NoError(t, err)
		return u
	}
	// newManager builds a manager with valid defaults for everything the test
	// is not exercising.
	newManager := func(rawURI string) (Manager, error) {
		return NewXDSPolicyManager(logger, mustParse(rawURI), "collector-abc")
	}

	t.Run("empty URI host and path", func(t *testing.T) {
		_, err := newManager("xds:")
		require.ErrorIs(t, err, ErrXDSMissingServerAddr)
	})

	t.Run("nil URI", func(t *testing.T) {
		_, err := NewXDSPolicyManager(logger, nil, "collector-abc")
		require.ErrorIs(t, err, ErrXDSMissingServerAddr)
	})

	t.Run("missing collector ID", func(t *testing.T) {
		_, err := NewXDSPolicyManager(logger, mustParse("xds://127.0.0.1:8080"), "")
		require.ErrorIs(t, err, ErrXDSMissingCollectorID)
	})

	t.Run("missing fleet ID", func(t *testing.T) {
		t.Setenv("FLEET_ID", "")
		_, err := NewXDSPolicyManager(logger, mustParse("xds://127.0.0.1:8080?project=my-project"), "collector-abc")
		require.ErrorIs(t, err, ErrXDSMissingFleetID)
	})

	t.Run("fleet ID from environment", func(t *testing.T) {
		t.Setenv("FLEET_ID", "fleet-from-env")
		mgr, err := NewXDSPolicyManager(logger, mustParse("xds://127.0.0.1:8080?project=my-project&region="+testRegion), "collector-abc")
		require.NoError(t, err)
		assert.Equal(t, "fleet-from-env", mgr.(*xdsPolicyManager).fleetID)
		assert.Equal(t, FormatFleetResourceName("my-project", testRegion, "fleet-from-env"), mgr.(*xdsPolicyManager).fleetName)
	})

	t.Run("environment wins over fleet query parameter", func(t *testing.T) {
		// The provider resolves the fleet environment-first, and the two must
		// agree: this value becomes the xDS node cluster selecting which
		// fleet's policies arrive, while the provider's becomes the
		// gcp.fleet_id attribute on the collector's own telemetry.
		t.Setenv("FLEET_ID", "fleet-from-env")
		mgr, err := newManager("xds://127.0.0.1:8080?gcp.fleet_id=fleet-from-uri&project=my-project&region=" + testRegion)
		require.NoError(t, err)
		m := mgr.(*xdsPolicyManager)
		assert.Equal(t, "fleet-from-env", m.fleetID)
		assert.Equal(t, FormatFleetResourceName("my-project", testRegion, "fleet-from-env"), m.fleetName)
		// The subscribed name must follow the same fleet, or the collector would
		// report one fleet as its cluster while asking for another's policies.
		assert.Equal(t, xdstpResourceName(testRegion, "my-project", "fleet-from-env"), m.resourceName)
	})

	t.Run("invalid fleet ID resource URI", func(t *testing.T) {
		t.Setenv("FLEET_ID", "")
		_, err := newManager("xds://127.0.0.1:8080?gcp.fleet_id=projects/my-project/fleets/fleet-1&project=my-project")
		require.ErrorIs(t, err, ErrXDSInvalidFleetID)
	})

	t.Run("invalid fleet ID resource name from environment", func(t *testing.T) {
		t.Setenv("FLEET_ID", "projects/only-two-parts")
		_, err := newManager("xds://127.0.0.1:8080?project=my-project")
		require.ErrorIs(t, err, ErrXDSInvalidFleetID)
	})

	t.Run("missing project", func(t *testing.T) {
		t.Setenv("FLEET_ID", "")
		_, err := newManager("xds://127.0.0.1:8080?gcp.fleet_id=fleet-1")
		require.ErrorIs(t, err, ErrXDSMissingProject)
	})

	t.Run("missing region", func(t *testing.T) {
		t.Setenv("FLEET_ID", "")
		_, err := newManager("xds://127.0.0.1:8080?gcp.fleet_id=fleet-1&project=my-project")
		require.ErrorIs(t, err, ErrXDSMissingRegion)
	})

	t.Run("invalid insecure flag", func(t *testing.T) {
		_, err := newManager("xds://127.0.0.1:8080?gcp.fleet_id=fleet-1&project=my-project&insecure=maybe")
		require.ErrorIs(t, err, ErrXDSInvalidInsecureFlag)
	})

	t.Run("valid URI", func(t *testing.T) {
		// Explicit, because the environment now outranks the URI and an
		// ambient FLEET_ID would otherwise decide this test's outcome.
		t.Setenv("FLEET_ID", "")

		uri := mustParse("xds://127.0.0.1:8080?gcp.fleet_id=fleet-1&project=my-project&region=" + testRegion + "&insecure=true")
		mgr, err := NewXDSPolicyManager(logger, uri, "collector-abc")
		require.NoError(t, err)
		assert.Equal(t, uri, mgr.URI())

		m := mgr.(*xdsPolicyManager)
		assert.Equal(t, "127.0.0.1:8080", m.serverAddr)
		assert.Equal(t, "collector-abc", m.collectorID)
		assert.Equal(t, "fleet-1", m.fleetID)
		assert.Equal(t, FormatFleetResourceName("my-project", testRegion, "fleet-1"), m.fleetName)
		assert.True(t, m.insecure)
		assert.Equal(t, xdstpResourceName(testRegion, "my-project", "fleet-1"), m.resourceName)

		// Asserted explicitly because every stream test overrides this field to
		// keep itself fast. If the constructor stopped setting it the zero value
		// would make Start's wait expire immediately -- silently disabling the
		// initial sync -- and no other test would notice.
		assert.Equal(t, defaultInitialSyncTimeout, m.initialSyncTimeout)
	})

}

// The resource name is what the control plane looks the fleet up by, so its
// exact spelling is the contract: a name that is off by one character
// subscribes to nothing, and no error says so.
func TestXDSTPResourceName(t *testing.T) {
	assert.Equal(t,
		"xdstp://telemetry-director.us-central1.xds.googleapis.com/google.telemetry.xds.v1.TelemetryCollector/projects/my-project/fleets/my-fleet/collectors/default",
		xdstpResourceName("us-central1", "my-project", "my-fleet"),
	)
}

func TestBuildNode_NodeID(t *testing.T) {
	logger := zap.NewNop()

	mustParse := func(rawURI string) *url.URL {
		t.Helper()
		u, err := url.Parse(rawURI)
		require.NoError(t, err)
		return u
	}

	// Node.Id must always be the same full Fleet resource name the collector
	// reports as gcp.fleet_id (FleetID()), so the control plane and the
	// telemetry backends agree on the fleet's identity.
	t.Run("short fleet ID is completed with the project number used by the subscription", func(t *testing.T) {
		clearXDSResolutionEnv(t)
		withGCEMetadata(t, fakeGCEMetadata{
			onGCE:            true,
			projectID:        "my-project",
			numericProjectID: "123456789",
			zone:             "us-central1-a",
		})

		mgr, err := NewXDSPolicyManager(logger, mustParse("xds://127.0.0.1:8080?gcp.fleet_id=fleet-1"), "collector-abc")
		require.NoError(t, err)
		m := mgr.(*xdsPolicyManager)
		node := m.buildNode()
		assert.Equal(t, "projects/123456789/locations/us-central1/fleets/fleet-1", node.GetId())
		assert.Equal(t, m.FleetID(), node.GetId())
		assert.Equal(t, "fleet-1", node.GetCluster())
		assert.Equal(t, "fleet-1", node.GetMetadata().GetFields()["gcp.fleet_id"].GetStringValue())
		assert.Equal(t, "my-project", node.GetMetadata().GetFields()["gcp.project_id"].GetStringValue())
		assert.Equal(t, "collector-abc", node.GetMetadata().GetFields()["service.instance.id"].GetStringValue())
	})

	t.Run("falls back to the project ID when no project number is available", func(t *testing.T) {
		clearXDSResolutionEnv(t)
		withGCEMetadata(t, fakeGCEMetadata{})

		mgr, err := NewXDSPolicyManager(logger, mustParse("xds://127.0.0.1:8080?gcp.fleet_id=fleet-1&project=my-project&region=us-central1"), "collector-abc")
		require.NoError(t, err)
		m := mgr.(*xdsPolicyManager)
		node := m.buildNode()
		assert.Equal(t, "projects/my-project/locations/us-central1/fleets/fleet-1", node.GetId())
		assert.Equal(t, m.FleetID(), node.GetId())
	})

	t.Run("full fleet resource name is sent as written", func(t *testing.T) {
		clearXDSResolutionEnv(t)
		withGCEMetadata(t, fakeGCEMetadata{
			onGCE:            true,
			projectID:        "my-project",
			numericProjectID: "123456789",
			zone:             "us-central1-a",
		})

		for _, name := range []string{
			"projects/my-project/locations/us-east1/fleets/fleet-1",
			"projects/123456789/locations/us-east1/fleets/fleet-1",
		} {
			mgr, err := NewXDSPolicyManager(logger, mustParse("xds://127.0.0.1:8080?gcp.fleet_id="+name), "collector-abc")
			require.NoError(t, err)
			m := mgr.(*xdsPolicyManager)
			node := m.buildNode()
			assert.Equal(t, name, node.GetId())
			assert.Equal(t, m.FleetID(), node.GetId())
			// The subscription, cluster and metadata keep the short ID.
			assert.Equal(t, "fleet-1", node.GetCluster())
			assert.Equal(t, "fleet-1", node.GetMetadata().GetFields()["gcp.fleet_id"].GetStringValue())
			assert.Equal(t, "us-east1", node.GetLocality().GetRegion())
		}
	})
}

func TestNewXDSPolicyManager_ProjectAndRegionResolution(t *testing.T) {
	logger := zap.NewNop()

	mustParse := func(rawURI string) *url.URL {
		t.Helper()
		u, err := url.Parse(rawURI)
		require.NoError(t, err)
		return u
	}

	t.Run("project_number and project query params stay distinct", func(t *testing.T) {
		clearXDSResolutionEnv(t)
		mgr, err := NewXDSPolicyManager(logger, mustParse("xds://127.0.0.1:8080?gcp.fleet_id=fleet-1&project_number=123456789&project=my-project&region="+testRegion), "collector-abc")
		require.NoError(t, err)
		m := mgr.(*xdsPolicyManager)
		assert.Equal(t, "123456789", m.projectNumber)
		assert.Equal(t, "my-project", m.projectID)
		assert.Equal(t, xdstpResourceName(testRegion, "123456789", "fleet-1"), m.resourceName)
	})

	t.Run("numeric project query param is treated as project number", func(t *testing.T) {
		clearXDSResolutionEnv(t)
		mgr, err := NewXDSPolicyManager(logger, mustParse("xds://127.0.0.1:8080?gcp.fleet_id=fleet-1&project=123456789&region="+testRegion), "collector-abc")
		require.NoError(t, err)
		m := mgr.(*xdsPolicyManager)
		assert.Equal(t, "123456789", m.projectNumber)
		assert.Empty(t, m.projectID)
		assert.Equal(t, xdstpResourceName(testRegion, "123456789", "fleet-1"), m.resourceName)
	})

	t.Run("GCE metadata fallback resolves project number, project ID, region, and zone", func(t *testing.T) {
		clearXDSResolutionEnv(t)
		withGCEMetadata(t, fakeGCEMetadata{
			onGCE:            true,
			projectID:        "my-project",
			numericProjectID: "123456789",
			zone:             "us-central1-a",
		})

		// Only fleet ID in URI; project and region come from GCE metadata.
		mgr, err := NewXDSPolicyManager(logger, mustParse("xds://127.0.0.1:8080?gcp.fleet_id=fleet-1"), "collector-abc")
		require.NoError(t, err)
		m := mgr.(*xdsPolicyManager)
		assert.Equal(t, "123456789", m.projectNumber)
		assert.Equal(t, "my-project", m.projectID)
		assert.Equal(t, "us-central1", m.region)
		assert.Equal(t, "us-central1-a", m.zone)
		assert.Equal(t, "projects/123456789/locations/us-central1/fleets/fleet-1", m.fleetName)
		assert.Equal(t, xdstpResourceName("us-central1", "123456789", "fleet-1"), m.resourceName)
	})

	t.Run("GCE metadata resolves numeric project number when URI supplies matching project ID", func(t *testing.T) {
		clearXDSResolutionEnv(t)
		withGCEMetadata(t, fakeGCEMetadata{
			onGCE:            true,
			projectID:        "my-project",
			numericProjectID: "123456789",
			zone:             "projects/123456789/zones/us-central1-a",
		})

		mgr, err := NewXDSPolicyManager(logger, mustParse("xds://127.0.0.1:8080?gcp.fleet_id=fleet-1&project=my-project"), "collector-abc")
		require.NoError(t, err)
		m := mgr.(*xdsPolicyManager)
		assert.Equal(t, "123456789", m.projectNumber)
		assert.Equal(t, "my-project", m.projectID)
		assert.Equal(t, "us-central1", m.region)
		assert.Equal(t, "us-central1-a", m.zone)
		assert.Equal(t, xdstpResourceName("us-central1", "123456789", "fleet-1"), m.resourceName)
	})

	t.Run("region query parameter supplies the region", func(t *testing.T) {
		clearXDSResolutionEnv(t)
		mgr, err := NewXDSPolicyManager(logger, mustParse("xds://127.0.0.1:8080?gcp.fleet_id=fleet-1&project=123456789&region=us-east1"), "collector-abc")
		require.NoError(t, err)
		m := mgr.(*xdsPolicyManager)
		assert.Equal(t, "us-east1", m.region)
		assert.Equal(t, xdstpResourceName("us-east1", "123456789", "fleet-1"), m.resourceName)
	})

	t.Run("GCE zone without a derivable region fails with missing region", func(t *testing.T) {
		clearXDSResolutionEnv(t)
		for _, zone := range []string{"", "nozone"} {
			withGCEMetadata(t, fakeGCEMetadata{
				onGCE:            true,
				projectID:        "my-project",
				numericProjectID: "123456789",
				zone:             zone,
			})
			_, err := NewXDSPolicyManager(logger, mustParse("xds://127.0.0.1:8080?gcp.fleet_id=fleet-1"), "collector-abc")
			require.ErrorIs(t, err, ErrXDSMissingRegion, "zone %q", zone)
		}
	})

	t.Run("GCE zone lookup error is reported with missing region", func(t *testing.T) {
		clearXDSResolutionEnv(t)
		zoneErr := errors.New("metadata unavailable")
		withGCEMetadata(t, fakeGCEMetadata{
			onGCE:            true,
			projectID:        "my-project",
			numericProjectID: "123456789",
			zoneErr:          zoneErr,
		})
		_, err := NewXDSPolicyManager(logger, mustParse("xds://127.0.0.1:8080?gcp.fleet_id=fleet-1"), "collector-abc")
		require.ErrorIs(t, err, ErrXDSMissingRegion)
		require.ErrorIs(t, err, zoneErr)
	})

	t.Run("CLOUD_REGION environment variable takes precedence over the region query parameter", func(t *testing.T) {
		clearXDSResolutionEnv(t)
		t.Setenv("CLOUD_REGION", "europe-west1")
		mgr, err := NewXDSPolicyManager(logger, mustParse("xds://127.0.0.1:8080?gcp.fleet_id=fleet-1&project=123456789&region=us-east1"), "collector-abc")
		require.NoError(t, err)
		m := mgr.(*xdsPolicyManager)
		assert.Equal(t, "europe-west1", m.region)
		assert.Equal(t, FormatFleetResourceName("123456789", "europe-west1", "fleet-1"), m.fleetName)
		assert.Equal(t, xdstpResourceName("europe-west1", "123456789", "fleet-1"), m.resourceName)
	})

	t.Run("full fleet resource URI supplies project, location, and short fleet ID", func(t *testing.T) {
		clearXDSResolutionEnv(t)
		mgr, err := NewXDSPolicyManager(logger, mustParse("xds://127.0.0.1:8080?gcp.fleet_id=projects/my-project/locations/us-east1/fleets/fleet-1"), "collector-abc")
		require.NoError(t, err)
		m := mgr.(*xdsPolicyManager)
		assert.Equal(t, "my-project", m.projectID)
		assert.Equal(t, "my-project", m.projectNumber)
		assert.Equal(t, "us-east1", m.region)
		assert.Equal(t, "projects/my-project/locations/us-east1/fleets/fleet-1", m.fleetName)
		assert.Equal(t, xdstpResourceName("us-east1", "my-project", "fleet-1"), m.resourceName)
	})

	t.Run("full fleet resource name with numeric project is reported as written", func(t *testing.T) {
		// GCE metadata completes the readable gcp.project_id but must not
		// rewrite the name: the same fleet would otherwise report two
		// different gcp.fleet_id values on and off GCE.
		clearXDSResolutionEnv(t)
		withGCEMetadata(t, fakeGCEMetadata{
			onGCE:            true,
			projectID:        "my-project",
			numericProjectID: "123456789",
			zone:             "us-central1-a",
		})

		mgr, err := NewXDSPolicyManager(logger, mustParse("xds://127.0.0.1:8080?gcp.fleet_id=projects/123456789/locations/us-central1/fleets/fleet-1"), "collector-abc")
		require.NoError(t, err)
		m := mgr.(*xdsPolicyManager)
		assert.Equal(t, "123456789", m.projectNumber)
		assert.Equal(t, "my-project", m.projectID)
		assert.Equal(t, "projects/123456789/locations/us-central1/fleets/fleet-1", m.fleetName)
		assert.Equal(t, xdstpResourceName("us-central1", "123456789", "fleet-1"), m.resourceName)
	})

	t.Run("full fleet resource name project takes precedence over project query parameter", func(t *testing.T) {
		clearXDSResolutionEnv(t)
		mgr, err := NewXDSPolicyManager(logger, mustParse("xds://127.0.0.1:8080?gcp.fleet_id=projects/fleet-project/locations/us-east1/fleets/fleet-1&project=query-project"), "collector-abc")
		require.NoError(t, err)
		m := mgr.(*xdsPolicyManager)
		assert.Equal(t, "fleet-project", m.projectID)
		assert.Equal(t, "projects/fleet-project/locations/us-east1/fleets/fleet-1", m.fleetName)
		assert.Equal(t, xdstpResourceName("us-east1", "fleet-project", "fleet-1"), m.resourceName)
	})

	t.Run("numeric project in full fleet resource name takes precedence over project_number parameter and environment", func(t *testing.T) {
		clearXDSResolutionEnv(t)
		t.Setenv("GOOGLE_CLOUD_PROJECT_NUMBER", "222")
		mgr, err := NewXDSPolicyManager(logger, mustParse("xds://127.0.0.1:8080?gcp.fleet_id=projects/111/locations/us-east1/fleets/fleet-1&project_number=333"), "collector-abc")
		require.NoError(t, err)
		m := mgr.(*xdsPolicyManager)
		assert.Equal(t, "111", m.projectNumber)
		assert.Empty(t, m.projectID)
		assert.Equal(t, "projects/111/locations/us-east1/fleets/fleet-1", m.fleetName)
		assert.Equal(t, xdstpResourceName("us-east1", "111", "fleet-1"), m.resourceName)
	})

	t.Run("full fleet resource name location takes precedence over region parameter and environment", func(t *testing.T) {
		// The subscription authority, the node locality and the reported
		// name must all say the same location, or the collector pulls
		// policies from one region while attributing itself to a fleet in
		// another.
		clearXDSResolutionEnv(t)
		t.Setenv("CLOUD_REGION", "europe-west1")
		mgr, err := NewXDSPolicyManager(logger, mustParse("xds://127.0.0.1:8080?gcp.fleet_id=projects/my-project/locations/us-east1/fleets/fleet-1&region=europe-west2"), "collector-abc")
		require.NoError(t, err)
		m := mgr.(*xdsPolicyManager)
		assert.Equal(t, "us-east1", m.region)
		assert.Equal(t, "projects/my-project/locations/us-east1/fleets/fleet-1", m.fleetName)
		assert.Equal(t, xdstpResourceName("us-east1", "my-project", "fleet-1"), m.resourceName)
	})

	t.Run("short fleet ID is completed to the same name on and off GCE", func(t *testing.T) {
		// gcp.fleet_id is what the Management Plane groups collectors by, so
		// a fleet must be spelled one way however its project was learned.
		const want = "projects/123456789/locations/us-central1/fleets/fleet-1"

		clearXDSResolutionEnv(t)
		withGCEMetadata(t, fakeGCEMetadata{
			onGCE:            true,
			projectID:        "my-project",
			numericProjectID: "123456789",
			zone:             "us-central1-a",
		})
		onGCE, err := NewXDSPolicyManager(logger, mustParse("xds://127.0.0.1:8080?gcp.fleet_id=fleet-1"), "collector-abc")
		require.NoError(t, err)
		assert.Equal(t, want, onGCE.(*xdsPolicyManager).fleetName)
		assert.Equal(t, "my-project", onGCE.(*xdsPolicyManager).projectID, "the readable ID is still reported as gcp.project_id")

		withGCEMetadata(t, fakeGCEMetadata{})
		offGCE, err := NewXDSPolicyManager(logger, mustParse("xds://127.0.0.1:8080?gcp.fleet_id=fleet-1&project_number=123456789&project=my-project&region=us-central1"), "collector-abc")
		require.NoError(t, err)
		assert.Equal(t, want, offGCE.(*xdsPolicyManager).fleetName)
	})

	t.Run("full fleet resource URI location takes precedence over GCE metadata zone", func(t *testing.T) {
		clearXDSResolutionEnv(t)
		withGCEMetadata(t, fakeGCEMetadata{
			onGCE:            true,
			projectID:        "my-project",
			numericProjectID: "123456789",
			zone:             "us-central1-a",
		})

		mgr, err := NewXDSPolicyManager(logger, mustParse("xds://127.0.0.1:8080?gcp.fleet_id=projects/my-project/locations/us-east1/fleets/fleet-1"), "collector-abc")
		require.NoError(t, err)
		m := mgr.(*xdsPolicyManager)
		assert.Equal(t, "us-east1", m.region)
		assert.Equal(t, "us-central1-a", m.zone)
		assert.Equal(t, "projects/my-project/locations/us-east1/fleets/fleet-1", m.fleetName)
		assert.Equal(t, xdstpResourceName("us-east1", "123456789", "fleet-1"), m.resourceName)
	})
}

func TestNewXDSPolicyManager_RegionPrecedence(t *testing.T) {
	gce := fakeGCEMetadata{onGCE: true, projectID: "my-project", numericProjectID: "123456789", zone: "us-central1-a"}

	for _, tc := range []struct {
		name   string
		env    map[string]string
		region string // the `region` URI parameter
		meta   fakeGCEMetadata
		want   string
	}{
		{name: "region parameter beats GCE zone", region: "us-east1", meta: gce, want: "us-east1"},
		{name: "CLOUD_REGION beats GCE zone", env: map[string]string{"CLOUD_REGION": "europe-west1"}, meta: gce, want: "europe-west1"},
		{name: "GOOGLE_CLOUD_REGION supplies the region", env: map[string]string{"GOOGLE_CLOUD_REGION": "europe-west4"}, want: "europe-west4"},
		{name: "CLOUD_REGION beats GOOGLE_CLOUD_REGION", env: map[string]string{"CLOUD_REGION": "europe-west1", "GOOGLE_CLOUD_REGION": "europe-west4"}, want: "europe-west1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearXDSResolutionEnv(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			withGCEMetadata(t, tc.meta)

			rawURI := "xds://127.0.0.1:8080?gcp.fleet_id=fleet-1&project_number=123456789"
			if tc.region != "" {
				rawURI += "&region=" + tc.region
			}
			u, err := url.Parse(rawURI)
			require.NoError(t, err)

			mgr, err := NewXDSPolicyManager(zap.NewNop(), u, "collector-abc")
			require.NoError(t, err)
			m := mgr.(*xdsPolicyManager)
			assert.Equal(t, tc.want, m.region)
			assert.Equal(t, xdstpResourceName(tc.want, "123456789", "fleet-1"), m.resourceName)
		})
	}
}

func TestParseFleetResourceName(t *testing.T) {
	project, location, fleetID, ok := ParseFleetResourceName("projects/my-project/locations/us-central1/fleets/my-fleet")
	assert.True(t, ok)
	assert.Equal(t, "my-project", project)
	assert.Equal(t, "us-central1", location)
	assert.Equal(t, "my-fleet", fleetID)

	for _, invalid := range []string{
		"",
		"my-fleet",
		"projects/my-project/fleets/my-fleet",
		"projects//locations/us-central1/fleets/my-fleet",
		"projects/my-project/locations//fleets/my-fleet",
		"projects/my-project/locations/us-central1/fleets/",
		"projects/my-project/locations/us-central1/fleets/my-fleet/extra",
	} {
		_, _, _, ok := ParseFleetResourceName(invalid)
		assert.False(t, ok, "expected %q to fail ParseFleetResourceName", invalid)
	}
}

func TestExtractPolicyProtos_TelemetryCollector(t *testing.T) {
	policyPayload, err := structpb.NewStruct(map[string]any{
		"name": "test-filter",
	})
	require.NoError(t, err)

	policyAny, err := anypb.New(policyPayload)
	require.NoError(t, err)

	collector := &xdsv1.TelemetryCollector{
		Policies: []*anypb.Any{policyAny},
	}

	collectorAny, err := anypb.New(collector)
	require.NoError(t, err)

	resp := &discoveryv3.DiscoveryResponse{
		VersionInfo: "v1",
		Resources:   []*anypb.Any{collectorAny},
	}

	manifest, err := extractManifest(resp)
	require.NoError(t, err)
	require.Len(t, manifest.policies, 1)

	// The policy comes back as the message it was packed as, not as a
	// flattened copy of it: nothing between the wire and the driver needs a
	// generic representation any more.
	got, ok := manifest.policies[0].(*structpb.Struct)
	require.True(t, ok)
	assert.True(t, proto.Equal(policyPayload, got))
}

func TestExtractPolicyProtos_Errors(t *testing.T) {
	validPayload, err := structpb.NewStruct(map[string]any{
		"name": "good-policy",
	})
	require.NoError(t, err)
	validPayloadAny, err := anypb.New(validPayload)
	require.NoError(t, err)

	unknownTypeAny := &anypb.Any{
		TypeUrl: "type.googleapis.com/does.not.Exist",
		Value:   []byte("garbage"),
	}

	tests := []struct {
		name        string
		resources   []*anypb.Any
		wantErr     error
		wantErrText string
		wantCount   int
	}{
		{
			name:      "no resources",
			resources: nil,
			wantCount: 0,
		},
		{
			name: "policy with empty Any",
			resources: func() []*anypb.Any {
				collectorAny, err := anypb.New(&xdsv1.TelemetryCollector{
					Policies: []*anypb.Any{{}},
				})
				require.NoError(t, err)
				return []*anypb.Any{collectorAny}
			}(),
			wantErr: ErrXDSPolicyMissingBody,
			// A bare Any carries no name, so the index is the only identifier.
			wantErrText: "index 0",
		},
		{
			name: "policy with unregistered type URL",
			resources: func() []*anypb.Any {
				collectorAny, err := anypb.New(&xdsv1.TelemetryCollector{
					Policies: []*anypb.Any{unknownTypeAny},
				})
				require.NoError(t, err)
				return []*anypb.Any{collectorAny}
			}(),
			wantErr:     ErrXDSPolicyDecode,
			wantErrText: "does.not.Exist",
		},
		{
			name: "valid and invalid policies in one collector",
			resources: func() []*anypb.Any {
				collectorAny, err := anypb.New(&xdsv1.TelemetryCollector{
					Policies: []*anypb.Any{validPayloadAny, unknownTypeAny},
				})
				require.NoError(t, err)
				return []*anypb.Any{collectorAny}
			}(),
			wantErr: ErrXDSPolicyDecode,
			// The decodable policy is still returned alongside the error.
			wantCount: 1,
		},
		{
			name:      "bare resource of an unknown type",
			resources: []*anypb.Any{unknownTypeAny},
			wantErr:   ErrXDSPolicyDecode,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			manifest, err := extractManifest(&discoveryv3.DiscoveryResponse{
				VersionInfo: "v1",
				Resources:   tc.resources,
			})

			if tc.wantErr == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, tc.wantErr)
				if tc.wantErrText != "" {
					assert.Contains(t, err.Error(), tc.wantErrText)
				}
			}
			assert.Len(t, manifest.policies, tc.wantCount)
		})
	}
}

// protoDriver claims a proto the way the real filter drivers do. Those drivers
// cannot be imported here, since they import this package, so the routing path
// is exercised against their protos with a stand-in driver.
type protoDriver struct {
	dummyPolicyDriver
	msg proto.Message

	// got records the message the driver was handed, so a test can assert what
	// actually reached it rather than only what came back out.
	got proto.Message
}

func (d *protoDriver) PolicyProto() proto.Message { return d.msg }

func (d *protoDriver) LoadPolicyProto(msg proto.Message) (Policy, error) {
	d.got = msg
	return &mockTransformationPolicy{name: protoStringField(msg, "id"), signals: []Signal{SignalLogs}}, nil
}

// protoStringField reads a top-level string field by name, or "" if the message
// has no such field. The stand-in driver has no generated accessors to call.
func protoStringField(msg proto.Message, name string) string {
	m := msg.ProtoReflect()
	fd := m.Descriptor().Fields().ByName(protoreflect.Name(name))
	if fd == nil || fd.Kind() != protoreflect.StringKind {
		return ""
	}
	return m.Get(fd).String()
}

// registerProtoDriverForTest registers a driver claiming msg, and unregisters
// it afterwards since the registry is process-global.
func registerProtoDriverForTest(t *testing.T, policyType string, msg proto.Message) *protoDriver {
	t.Helper()
	d := &protoDriver{msg: msg}
	require.NoError(t, RegisterPolicyDriver(policyType, d))
	t.Cleanup(func() {
		delete(policyRegistry, policyType)
		delete(policyProtoRegistry, msg.ProtoReflect().Descriptor().FullName())
	})
	return d
}

// TestMakePolicySetFromProtos_RoutesBareProtoToItsDriver covers a policy shaped
// the way a control plane actually sends one: a bare LogFilterPolicy whose body
// carries no "type" field, because the proto has no such field. The policy type
// has to come from the driver that claimed the proto.
//
// Deriving it from the type URL instead produced "LogFilterPolicy", which no
// driver is registered under, so every policy of this shape was rejected and
// took its whole revision down with it.
func TestMakePolicySetFromProtos_RoutesBareProtoToItsDriver(t *testing.T) {
	d := registerProtoDriverForTest(t, "log_filter", &policyv1.LogFilterPolicy{})

	policy := &policyv1.LogFilterPolicy{Id: "retain-errors"}

	ps, err := MakePolicySetFromProtos("projects/p/locations/l/policySets/ps", "v1", []proto.Message{policy})
	require.NoError(t, err)
	require.Len(t, ps.Policies, 1)
	assert.Equal(t, "projects/p/locations/l/policySets/ps", ps.PolicySetID)
	assert.Contains(t, ps.Policies, "retain-errors")

	// The driver is handed the very message that was decoded off the wire.
	// Nothing re-serializes it on the way, which is the point of the path.
	assert.Same(t, policy, d.got)
}

// TestMakePolicySetFromProtos_UnclaimedProtoIsRejectedByName checks that a
// policy no driver claims is reported by proto name, which is the thing an
// operator needs in order to tell a typo apart from a collector built without
// that policy.
func TestMakePolicySetFromProtos_UnclaimedProtoIsRejectedByName(t *testing.T) {
	// Nothing registers MetricFilterPolicy in this test binary.
	ps, err := MakePolicySetFromProtos("projects/p/locations/l/policySets/ps", "v1", []proto.Message{&policyv1.MetricFilterPolicy{}})

	require.ErrorIs(t, err, ErrPolicyTypeNotFound)
	assert.Contains(t, err.Error(), "google.telemetry.policy.v1.MetricFilterPolicy")
	assert.Empty(t, ps.Policies)
}

// TestMakePolicySetFromProtos_KeepsUsablePoliciesFromAMixedRevision pins the
// best-effort contract on the proto path: one unroutable policy does not cost
// the revision the policies that were understood. The xDS manager depends on
// this to tell a partially bad revision from a completely bad one.
func TestMakePolicySetFromProtos_KeepsUsablePoliciesFromAMixedRevision(t *testing.T) {
	registerProtoDriverForTest(t, "log_filter", &policyv1.LogFilterPolicy{})

	ps, err := MakePolicySetFromProtos("projects/p/locations/l/policySets/ps", "v1", []proto.Message{
		&policyv1.TraceFilterPolicy{Id: "unclaimed"},
		&policyv1.LogFilterPolicy{Id: "usable"},
	})

	require.ErrorIs(t, err, ErrPolicyTypeNotFound)
	// The failure is reported by position, since a bare proto has no name of
	// its own to quote back.
	assert.Contains(t, err.Error(), "index 0")
	require.Len(t, ps.Policies, 1)
	assert.Contains(t, ps.Policies, "usable")
}

func TestTokenAuth_RequireTransportSecurity(t *testing.T) {
	// Bearer tokens must never be sent over a connection without transport
	// security, so gRPC has to refuse the combination on our behalf.
	assert.True(t, (&TokenAuth{}).RequireTransportSecurity())
}

// dummyPolicyDriver stands in for a policy component across the manager tests.
//
// It claims google.protobuf.Struct so that tests can put an arbitrary policy
// body on the wire without depending on a real policy schema, and still be
// routed the way a real policy is: by the identity of the message, not by a
// field inside it.
type dummyPolicyDriver struct{}

func (d *dummyPolicyDriver) LoadPolicy(raw map[string]any) (Policy, error) {
	name, _ := raw["name"].(string)
	return &mockTransformationPolicy{name: name, signals: []Signal{SignalLogs}}, nil
}

func (d *dummyPolicyDriver) PolicyProto() proto.Message { return &structpb.Struct{} }

func (d *dummyPolicyDriver) LoadPolicyProto(msg proto.Message) (Policy, error) {
	s, ok := msg.(*structpb.Struct)
	if !ok {
		return nil, fmt.Errorf("%w: expected *structpb.Struct, got %T", ErrPolicyProtoMismatch, msg)
	}
	return d.LoadPolicy(s.AsMap())
}

// registerDummyDriverForTest registers dummyPolicyDriver under
// "mock_transformation", tolerating the registration another test already made:
// the registry is process-global and has no removal API, and every caller wants
// the same driver in place.
func registerDummyDriverForTest(t *testing.T) {
	t.Helper()
	if _, ok := policyRegistry["mock_transformation"]; ok {
		return
	}
	require.NoError(t, RegisterPolicyDriver("mock_transformation", &dummyPolicyDriver{}))
}

func TestXDSPolicyLifecycle_SetActivePolicySet(t *testing.T) {
	registerDummyDriverForTest(t)

	policyPayload, err := structpb.NewStruct(map[string]any{
		"name": "log-filter-policy",
	})
	require.NoError(t, err)

	policyAny, err := anypb.New(policyPayload)
	require.NoError(t, err)

	collector := &xdsv1.TelemetryCollector{
		PolicySetRevision: "projects/123456/locations/global/policySets/prod-ps/revisions/rev-xds-100",
		Policies:          []*anypb.Any{policyAny},
	}

	collectorAny, err := anypb.New(collector)
	require.NoError(t, err)

	resp := &discoveryv3.DiscoveryResponse{
		VersionInfo: "rev-xds-100",
		Resources:   []*anypb.Any{collectorAny},
	}

	manifest, err := extractManifest(resp)
	require.NoError(t, err)

	psID, revID, ok := ParsePolicySetRevision(manifest.policySetRevision)
	require.True(t, ok)

	// Step 1: MakePolicySetFromProtos
	ps, err := MakePolicySetFromProtos(psID, revID, manifest.policies)
	require.NoError(t, err)
	require.NotNil(t, ps)

	// Step 2: SetActivePolicySet
	SetActivePolicySet(ps)
	t.Cleanup(func() {
		for ActivePolicySet() != nil {
			RollbackActivePolicySet()
		}
	})

	active := ActivePolicySet()
	require.NotNil(t, active)
	assert.Equal(t, "rev-xds-100", active.RevisionID)
	assert.Equal(t, "projects/123456/locations/global/policySets/prod-ps", active.PolicySetID)
	assert.Len(t, active.Policies, 1)
	assert.Contains(t, active.Policies, "log-filter-policy")
}

func TestExtractManifest_TelemetryCollector(t *testing.T) {
	now := time.Now().Truncate(time.Microsecond)
	policyPayload, err := structpb.NewStruct(map[string]any{
		"name": "log-filter-policy",
	})
	require.NoError(t, err)

	policyAny, err := anypb.New(policyPayload)
	require.NoError(t, err)

	collector := &xdsv1.TelemetryCollector{
		PolicySetRevision:           "projects/123456/locations/global/policySets/prod-ps/revisions/r1",
		PolicySetRevisionCreateTime: timestamppb.New(now),
		Policies:                    []*anypb.Any{policyAny},
	}
	collectorAny, err := anypb.New(collector)
	require.NoError(t, err)

	resp := &discoveryv3.DiscoveryResponse{
		VersionInfo: "v1",
		Resources:   []*anypb.Any{collectorAny},
	}

	manifest, err := extractManifest(resp)
	require.NoError(t, err)
	assert.Equal(t, "projects/123456/locations/global/policySets/prod-ps/revisions/r1", manifest.policySetRevision)
	assert.True(t, now.Equal(manifest.revisionCreateTime))
	require.Len(t, manifest.policies, 1)
}

func TestExtractManifest_LegacyV1Alpha1TelemetryCollector(t *testing.T) {
	now := time.Now().Truncate(time.Microsecond)
	rawPolicy := &policyv1.LogFilterPolicy{
		Id:     "legacy-log-filter-policy",
		Action: policyv1.Action_ACTION_DROP.Enum(),
		Matchers: []*policyv1.LogMatcher{
			{
				Target: &policyv1.LogFieldSelector{
					Target: &policyv1.LogFieldSelector_RecordField{
						RecordField: policyv1.LogRecordField_LOG_RECORD_FIELD_SEVERITY_TEXT,
					},
				},
				Predicate: &policyv1.Predicate{Kind: &policyv1.Predicate_Glob{Glob: "DEBUG*"}},
			},
		},
	}
	policyWireBytes, err := proto.Marshal(rawPolicy)
	require.NoError(t, err)

	policyAny := &anypb.Any{
		TypeUrl: "type.googleapis.com/google.telemetry.policy.v1alpha1.LogFilterPolicy",
		Value:   policyWireBytes,
	}

	collector := &xdsv1.TelemetryCollector{
		PolicySetRevision:           "projects/123456/locations/global/policySets/prod-ps/revisions/r-legacy",
		PolicySetRevisionCreateTime: timestamppb.New(now),
		Policies:                    []*anypb.Any{policyAny},
	}
	wireBytes, err := proto.Marshal(collector)
	require.NoError(t, err)

	resp := &discoveryv3.DiscoveryResponse{
		VersionInfo: "v1-legacy",
		TypeUrl:     legacyXDSPolicyTypeURL,
		Resources: []*anypb.Any{{
			TypeUrl: legacyXDSPolicyTypeURL,
			Value:   wireBytes,
		}},
	}

	manifest, err := extractManifest(resp)
	require.NoError(t, err)
	assert.Equal(t, "projects/123456/locations/global/policySets/prod-ps/revisions/r-legacy", manifest.policySetRevision)
	assert.True(t, now.Equal(manifest.revisionCreateTime))
	require.Len(t, manifest.policies, 1)

	decoded, ok := manifest.policies[0].(*policyv1.LogFilterPolicy)
	require.True(t, ok, "expected *policyv1.LogFilterPolicy, got %T", manifest.policies[0])
	assert.True(t, proto.Equal(rawPolicy, decoded), "decoded v1 policy should match wire-compatible v1alpha1 payload")
}

func TestProtoFromAny_LegacyV1Alpha1PolicyTypeURL(t *testing.T) {
	want := &policyv1.LogFilterPolicy{
		Id:     "drop-debug",
		Action: policyv1.Action_ACTION_DROP.Enum(),
	}
	wireBytes, err := proto.Marshal(want)
	require.NoError(t, err)

	tests := []struct {
		name    string
		typeURL string
		wantOK  bool
	}{
		{
			name:    "standard googleapis prefix",
			typeURL: "type.googleapis.com/google.telemetry.policy.v1alpha1.LogFilterPolicy",
			wantOK:  true,
		},
		{
			name:    "https custom domain prefix",
			typeURL: "https://type.googleapis.com/google.telemetry.policy.v1alpha1.LogFilterPolicy",
			wantOK:  true,
		},
		{
			name:    "bare message full name",
			typeURL: "google.telemetry.policy.v1alpha1.LogFilterPolicy",
			wantOK:  true,
		},
		{
			name:    "unknown message in v1alpha1 package",
			typeURL: "type.googleapis.com/google.telemetry.policy.v1alpha1.DoesNotExist",
			wantOK:  false,
		},
		{
			name:    "foreign package with embedded v1alpha1 prefix",
			typeURL: "type.googleapis.com/other.google.telemetry.policy.v1alpha1.LogFilterPolicy",
			wantOK:  false,
		},
		{
			name:    "empty message name after v1alpha1 prefix",
			typeURL: "type.googleapis.com/google.telemetry.policy.v1alpha1.",
			wantOK:  false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := &anypb.Any{
				TypeUrl: tc.typeURL,
				Value:   wireBytes,
			}
			msg, err := protoFromAny(in)
			// Verify caller input is never mutated.
			assert.Equal(t, tc.typeURL, in.GetTypeUrl())
			if tc.wantOK {
				require.NoError(t, err)
				decoded, ok := msg.(*policyv1.LogFilterPolicy)
				require.True(t, ok, "expected *policyv1.LogFilterPolicy, got %T", msg)
				assert.True(t, proto.Equal(want, decoded))
				return
			}
			require.ErrorIs(t, err, ErrXDSPolicyDecode)
			assert.Contains(t, err.Error(), tc.typeURL, "error should report the original incoming type URL")
		})
	}
}

func TestExtractManifest_V1CollectorWithLegacyV1Alpha1Policy(t *testing.T) {
	want := &policyv1.LogFilterPolicy{
		Id:     "mixed-rollout-policy",
		Action: policyv1.Action_ACTION_KEEP.Enum(),
	}
	policyWireBytes, err := proto.Marshal(want)
	require.NoError(t, err)

	collectorAny, err := anypb.New(&xdsv1.TelemetryCollector{
		PolicySetRevision: "projects/123456/locations/global/policySets/prod-ps/revisions/r-mixed",
		Policies: []*anypb.Any{{
			TypeUrl: "type.googleapis.com/google.telemetry.policy.v1alpha1.LogFilterPolicy",
			Value:   policyWireBytes,
		}},
	})
	require.NoError(t, err)

	manifest, err := extractManifest(&discoveryv3.DiscoveryResponse{
		VersionInfo: "v1-mixed",
		TypeUrl:     xdsPolicyTypeURL,
		Resources:   []*anypb.Any{collectorAny},
	})
	require.NoError(t, err)
	require.Len(t, manifest.policies, 1)
	decoded, ok := manifest.policies[0].(*policyv1.LogFilterPolicy)
	require.True(t, ok)
	assert.True(t, proto.Equal(want, decoded))
}

func TestExtractManifest_BareLegacyV1Alpha1Policy(t *testing.T) {
	want := &policyv1.LogFilterPolicy{
		Id:     "bare-legacy-policy",
		Action: policyv1.Action_ACTION_DROP.Enum(),
	}
	wireBytes, err := proto.Marshal(want)
	require.NoError(t, err)

	manifest, err := extractManifest(&discoveryv3.DiscoveryResponse{
		VersionInfo: "v1-bare",
		Resources: []*anypb.Any{{
			TypeUrl: "type.googleapis.com/google.telemetry.policy.v1alpha1.LogFilterPolicy",
			Value:   wireBytes,
		}},
	})
	require.NoError(t, err)
	require.Len(t, manifest.policies, 1)
	decoded, ok := manifest.policies[0].(*policyv1.LogFilterPolicy)
	require.True(t, ok)
	assert.True(t, proto.Equal(want, decoded))
}

func TestXDSPolicyLifecycle_EmptyPolicySetWithRevision(t *testing.T) {
	createTime := time.Now().Truncate(time.Microsecond).Add(-5 * time.Minute)
	collector := &xdsv1.TelemetryCollector{
		PolicySetRevision:           "projects/123456/locations/global/policySets/empty-ps/revisions/rev-empty",
		PolicySetRevisionCreateTime: timestamppb.New(createTime),
		Policies:                    nil,
	}
	collectorAny, err := anypb.New(collector)
	require.NoError(t, err)

	resp := &discoveryv3.DiscoveryResponse{
		VersionInfo: "xds-version-ignored",
		Resources:   []*anypb.Any{collectorAny},
	}

	manifest, err := extractManifest(resp)
	require.NoError(t, err)
	require.Empty(t, manifest.policies)
	assert.Equal(t, "projects/123456/locations/global/policySets/empty-ps/revisions/rev-empty", manifest.policySetRevision)

	psID, revID, ok := ParsePolicySetRevision(manifest.policySetRevision)
	require.True(t, ok)
	assert.Equal(t, "projects/123456/locations/global/policySets/empty-ps", psID)
	assert.Equal(t, "rev-empty", revID)

	ps, err := MakePolicySetFromProtos(psID, revID, manifest.policies)
	require.NoError(t, err)
	ps.RevisionCreateTime = manifest.revisionCreateTime

	SetActivePolicySet(ps)
	t.Cleanup(func() {
		for ActivePolicySet() != nil {
			RollbackActivePolicySet()
		}
	})

	active := ActivePolicySet()
	require.NotNil(t, active)
	assert.Equal(t, "rev-empty", active.RevisionID)
	assert.Equal(t, "projects/123456/locations/global/policySets/empty-ps", active.PolicySetID)
	assert.True(t, createTime.Equal(active.RevisionCreateTime))
	assert.Empty(t, active.Policies)
}

func TestHandleResponse_MissingPolicySetRevisionRejects(t *testing.T) {
	policyPayload, err := structpb.NewStruct(map[string]any{
		"name": "log-filter-policy",
	})
	require.NoError(t, err)
	policyAny, err := anypb.New(policyPayload)
	require.NoError(t, err)

	collector := &xdsv1.TelemetryCollector{
		Policies: []*anypb.Any{policyAny},
	}
	collectorAny, err := anypb.New(collector)
	require.NoError(t, err)

	resp := &discoveryv3.DiscoveryResponse{
		VersionInfo: "v1",
		Resources:   []*anypb.Any{collectorAny},
	}

	m := &xdsPolicyManager{logger: zap.NewNop()}
	prevActive := ActivePolicySet()
	m.handleResponse(resp)
	assert.Equal(t, prevActive, ActivePolicySet())
}

func TestHandleResponse_EmptyTelemetryCollectorAppliesEmptyPolicySet(t *testing.T) {
	collectorAny, err := anypb.New(&xdsv1.TelemetryCollector{})
	require.NoError(t, err)

	resp := &discoveryv3.DiscoveryResponse{
		VersionInfo: "v1-empty",
		Resources:   []*anypb.Any{collectorAny},
	}

	t.Cleanup(func() {
		for ActivePolicySet() != nil {
			RollbackActivePolicySet()
		}
	})

	m := &xdsPolicyManager{logger: zap.NewNop(), ready: make(chan struct{})}
	m.handleResponse(resp)

	active := ActivePolicySet()
	require.NotNil(t, active)
	assert.Equal(t, "v1-empty", active.RevisionID)
	assert.Empty(t, active.PolicySetID)
	assert.Empty(t, active.Policies)
	assert.Equal(t, "v1-empty", m.LastAppliedVersion())
}

func TestHandleResponse_MalformedPolicySetRevisionRejects(t *testing.T) {
	collector := &xdsv1.TelemetryCollector{
		PolicySetRevision: "not-canonical-format",
	}
	collectorAny, err := anypb.New(collector)
	require.NoError(t, err)

	resp := &discoveryv3.DiscoveryResponse{
		VersionInfo: "v1",
		Resources:   []*anypb.Any{collectorAny},
	}

	m := &xdsPolicyManager{logger: zap.NewNop()}
	prevActive := ActivePolicySet()
	m.handleResponse(resp)
	assert.Equal(t, prevActive, ActivePolicySet())
}

// handleResponse exercises the decode and watch pipeline directly with a
// synthetic DiscoveryResponse.
func (m *xdsPolicyManager) handleResponse(resp *discoveryv3.DiscoveryResponse) {
	decoder := &telemetryCollectorDecoder{m: m}
	watcher := &policyResourceWatcher{m: m}
	if len(resp.GetResources()) == 0 {
		watcher.ResourceError(errors.New("resource has been removed"), func() {})
		return
	}
	for _, r := range resp.GetResources() {
		res, err := decoder.Decode(xdsclient.NewAnyProto(r), xdsclient.DecodeOptions{
			Version: resp.GetVersionInfo(),
		})
		if err != nil {
			if m.LastAppliedVersion() == "" {
				watcher.ResourceError(err, func() {})
			} else {
				watcher.AmbientError(err, func() {})
			}
			return
		}
		if res != nil && res.Resource != nil {
			watcher.ResourceChanged(res.Resource, func() {})
		}
	}
}
