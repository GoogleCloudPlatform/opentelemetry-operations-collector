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
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	discoveryv3 "github.com/envoyproxy/go-control-plane/envoy/service/discovery/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/structpb"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
	xdsv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/xds/v1"
)

// fakeADSServer is an in-memory AggregatedDiscoveryService. Each time a client
// opens a stream, the next handler in `handlers` runs; once they are exhausted,
// the stream blocks until the client goes away. Requests received from the
// client are recorded for assertions.
type fakeADSServer struct {
	discoveryv3.UnimplementedAggregatedDiscoveryServiceServer

	mu       sync.Mutex
	handlers []func(discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error
	attempts int
	requests []*discoveryv3.DiscoveryRequest

	// streamOpened receives a value each time a client opens a stream.
	streamOpened chan struct{}
}

func (s *fakeADSServer) StreamAggregatedResources(stream discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error {
	s.mu.Lock()
	attempt := s.attempts
	s.attempts++
	var handler func(discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error
	if attempt < len(s.handlers) {
		handler = s.handlers[attempt]
	}
	s.mu.Unlock()

	select {
	case s.streamOpened <- struct{}{}:
	default:
	}

	if handler == nil {
		// No behavior left to script: hold the stream open until the client
		// disconnects, so the manager settles instead of spinning.
		<-stream.Context().Done()
		return stream.Context().Err()
	}
	return handler(stream)
}

// recv reads one request from the stream and records it.
func (s *fakeADSServer) recv(stream discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) (*discoveryv3.DiscoveryRequest, error) {
	req, err := stream.Recv()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.requests = append(s.requests, req)
	s.mu.Unlock()
	return req, nil
}

func (s *fakeADSServer) attemptCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.attempts
}

func (s *fakeADSServer) recordedRequests() []*discoveryv3.DiscoveryRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*discoveryv3.DiscoveryRequest(nil), s.requests...)
}

// startFakeADSServer serves the given fake over an in-memory listener and
// returns a dial option that reaches it.
func startFakeADSServer(t *testing.T, srv *fakeADSServer) grpc.DialOption {
	t.Helper()

	lis := bufconn.Listen(1024 * 1024)
	grpcServer := grpc.NewServer()
	discoveryv3.RegisterAggregatedDiscoveryServiceServer(grpcServer, srv)

	go func() {
		// Errors here are expected once the listener is closed during cleanup.
		_ = grpcServer.Serve(lis)
	}()
	t.Cleanup(grpcServer.Stop)

	return grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
		return lis.DialContext(ctx)
	})
}

// testResourceName is the xdstp:// name newTestManager's URI subscribes to.
// It is spelled out rather than derived with xdstpResourceName, so a manager
// that stops setting the name, or builds it wrong, cannot pass by agreeing
// with itself.
const testResourceName = "xdstp://telemetry-director." + testRegion + ".xds.googleapis.com/google.telemetry.xds.v1.TelemetryCollector/projects/my-project/fleets/fleet-1/collectors/default"

// newTestManager builds a manager wired to the fake server, with a negligible
// backoff so reconnect tests stay fast.
func newTestManager(t *testing.T, dialOpt grpc.DialOption) *xdsPolicyManager {
	t.Helper()

	u, err := url.Parse("xds://127.0.0.1:8080?insecure=true&gcp.fleet_id=fleet-1&project=my-project&region=" + testRegion)
	require.NoError(t, err)

	mgr, err := NewXDSPolicyManager(zaptest.NewLogger(t), u, "collector-abc")
	require.NoError(t, err)

	m := mgr.(*xdsPolicyManager)
	m.backoffInitial = time.Millisecond
	m.backoffMax = 2 * time.Millisecond
	// Several tests drive servers that never answer; without this Start would
	// sit out the full production timeout in each of them.
	m.initialSyncTimeout = 10 * time.Millisecond
	m.extraDialOpts = []grpc.DialOption{dialOpt}
	return m
}

func policyPayloadAny(t *testing.T, name string) *anypb.Any {
	t.Helper()

	payload, err := structpb.NewStruct(map[string]any{
		"name": name,
	})
	require.NoError(t, err)

	payloadAny, err := anypb.New(payload)
	require.NoError(t, err)

	return payloadAny
}

func collectorResource(t *testing.T, rev string, policies ...*anypb.Any) *anypb.Any {
	t.Helper()

	collectorAny, err := anypb.New(&xdsv1.TelemetryCollector{
		PolicySetRevision: "projects/my-project/locations/global/policySets/fleet-1/revisions/" + rev,
		Policies:          policies,
	})
	require.NoError(t, err)

	return collectorAny
}

// policyResource builds a DiscoveryResponse resource carrying a single policy
// and a canonical PolicySet revision.
//
// The body is a bare Struct with no policy type in it: routing is by message
// identity, and dummyPolicyDriver is the driver registered for that message.
func policyResource(t *testing.T, name, rev string) *anypb.Any {
	t.Helper()
	return collectorResource(t, rev, policyPayloadAny(t, name))
}

// resetActivePolicySet clears the package-global policy state so tests that
// activate a policy set do not leak into each other.
func resetActivePolicySet(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		for ActivePolicySet() != nil {
			RollbackActivePolicySet()
		}
	})
}

func TestXDSPolicyManager_ReconnectsWithBackoff(t *testing.T) {
	registerDummyDriverForTest(t)
	resetActivePolicySet(t)

	ackReceived := make(chan *discoveryv3.DiscoveryRequest, 1)

	srv := &fakeADSServer{streamOpened: make(chan struct{}, 8)}
	srv.handlers = []func(discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error{
		// Attempt 1: drop the stream immediately, before sending anything.
		func(stream discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error {
			if _, err := srv.recv(stream); err != nil {
				return err
			}
			return errors.New("simulated stream failure")
		},
		// Attempt 2: deliver a policy, collect the ACK, then drop the stream.
		func(stream discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error {
			if _, err := srv.recv(stream); err != nil {
				return err
			}
			if err := stream.Send(&discoveryv3.DiscoveryResponse{
				VersionInfo: "rev-1",
				Nonce:       "nonce-1",
				TypeUrl:     xdsPolicyTypeURL,
				Resources:   []*anypb.Any{policyResource(t, "log-filter", "rev-1")},
			}); err != nil {
				return err
			}
			ack, err := srv.recv(stream)
			if err != nil {
				return err
			}
			ackReceived <- ack
			return errors.New("simulated stream failure after ACK")
		},
		// Attempt 3: record the reconnect request, then hold the stream open.
		func(stream discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error {
			if _, err := srv.recv(stream); err != nil {
				return err
			}
			<-stream.Context().Done()
			return stream.Context().Err()
		},
	}

	m := newTestManager(t, startFakeADSServer(t, srv))
	m.initialSyncTimeout = 5 * time.Second
	require.NoError(t, m.Start())
	t.Cleanup(func() { require.NoError(t, m.Stop()) })
	require.NotNil(t, ActivePolicySet(), "Start must wait past transient attempt 1 failure for attempt 2's policy set")

	// The policy from the second attempt must be ACKed with its version+nonce.
	var ack *discoveryv3.DiscoveryRequest
	select {
	case ack = <-ackReceived:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for ACK")
	}
	assert.Equal(t, "rev-1", ack.GetVersionInfo())
	assert.Equal(t, "nonce-1", ack.GetResponseNonce())
	assert.Nil(t, ack.GetErrorDetail(), "a valid policy set must be ACKed, not NACKed")

	// The manager must come back after each drop, reaching the third attempt.
	// attemptCount increments as soon as the fake server opens a stream, but a
	// request is only recorded once the client's first message on that stream
	// is received. Wait for the third stream's initial request as well (initial
	// 1, initial 2, ACK 2, initial 3) so the reconnect assertions below do not
	// race with it and observe attempt 2's ACK instead.
	require.Eventually(t, func() bool {
		return srv.attemptCount() >= 3 && len(srv.recordedRequests()) >= 4
	}, 10*time.Second, 10*time.Millisecond, "manager did not reconnect after stream failures")

	// The policy set from the dropped stream stays active across reconnects, so
	// the rest of the pipeline keeps running on it.
	active := ActivePolicySet()
	require.NotNil(t, active)
	assert.Equal(t, "rev-1", active.RevisionID)
	assert.Contains(t, active.Policies, "log-filter")

	// On reconnect the client reports the version it is still running.
	requests := srv.recordedRequests()
	require.GreaterOrEqual(t, len(requests), 3)
	initial := requests[0]
	assert.Empty(t, initial.GetVersionInfo(), "first request has nothing applied yet")
	assert.Equal(t, "projects/my-project/locations/"+testRegion+"/fleets/fleet-1", initial.GetNode().GetId())
	assert.Equal(t, "fleet-1", initial.GetNode().GetCluster())
	assert.Equal(t, testRegion, initial.GetNode().GetLocality().GetRegion())
	assert.Empty(t, initial.GetNode().GetLocality().GetZone())
	assert.Equal(t, map[string]any{
		"service.instance.id": "collector-abc",
		"gcp.fleet_id":        "fleet-1",
		"gcp.project_id":      "my-project",
		"cloud.region":        testRegion,
	}, initial.GetNode().GetMetadata().AsMap())

	reconnect := requests[len(requests)-1]
	assert.Equal(t, "rev-1", reconnect.GetVersionInfo(), "reconnect must resend the last applied version")
	assert.Empty(t, reconnect.GetResponseNonce(), "a fresh stream carries no nonce")

	// Every request restates the subscription, the first on each stream and
	// the ACK alike. A request without it would leave the control plane no
	// fleet to look up.
	for i, req := range requests {
		assert.Equal(t, []string{testResourceName}, req.GetResourceNames(), "request %d", i)
	}
}

func TestXDSPolicyManager_PopulatesNodeLocalityAndMetadataFromGCEMetadata(t *testing.T) {
	clearXDSResolutionEnv(t)
	withGCEMetadata(t, fakeGCEMetadata{
		onGCE:            true,
		projectID:        "my-project",
		numericProjectID: "123456789",
		zone:             "us-central1-a",
	})

	reqReceived := make(chan *discoveryv3.DiscoveryRequest, 1)
	srv := &fakeADSServer{streamOpened: make(chan struct{}, 8)}
	srv.handlers = []func(discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error{
		func(stream discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error {
			req, err := srv.recv(stream)
			if err != nil {
				return err
			}
			reqReceived <- req
			<-stream.Context().Done()
			return stream.Context().Err()
		},
	}

	dialOpt := startFakeADSServer(t, srv)
	u, err := url.Parse("xds://127.0.0.1:8080?insecure=true&gcp.fleet_id=fleet-1")
	require.NoError(t, err)

	mgr, err := NewXDSPolicyManager(zaptest.NewLogger(t), u, "collector-abc")
	require.NoError(t, err)
	m := mgr.(*xdsPolicyManager)
	m.initialSyncTimeout = 10 * time.Millisecond
	m.extraDialOpts = []grpc.DialOption{dialOpt}

	require.NoError(t, m.Start())
	t.Cleanup(func() { require.NoError(t, m.Stop()) })

	var req *discoveryv3.DiscoveryRequest
	select {
	case req = <-reqReceived:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for DiscoveryRequest")
	}

	assert.Equal(t, []string{
		"xdstp://telemetry-director.us-central1.xds.googleapis.com/google.telemetry.xds.v1.TelemetryCollector/projects/123456789/fleets/fleet-1/collectors/default",
	}, req.GetResourceNames())
	// Node.Id is the same project-number-based Fleet name as the subscription
	// and the reported gcp.fleet_id, not the readable project ID.
	assert.Equal(t, "projects/123456789/locations/us-central1/fleets/fleet-1", req.GetNode().GetId())
	assert.Equal(t, "us-central1", req.GetNode().GetLocality().GetRegion())
	assert.Equal(t, "us-central1-a", req.GetNode().GetLocality().GetZone())
	assert.Equal(t, map[string]any{
		"service.instance.id":     "collector-abc",
		"gcp.fleet_id":            "fleet-1",
		"gcp.project_id":          "my-project",
		"cloud.region":            "us-central1",
		"cloud.availability_zone": "us-central1-a",
	}, req.GetNode().GetMetadata().AsMap())
}

func TestXDSPolicyManager_NACKsUndecodableResource(t *testing.T) {
	resetActivePolicySet(t)

	nackReceived := make(chan *discoveryv3.DiscoveryRequest, 1)

	srv := &fakeADSServer{streamOpened: make(chan struct{}, 8)}
	srv.handlers = []func(discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error{
		func(stream discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error {
			if _, err := srv.recv(stream); err != nil {
				return err
			}
			// A resource whose type URL is not in the proto registry.
			if err := stream.Send(&discoveryv3.DiscoveryResponse{
				VersionInfo: "rev-bad",
				Nonce:       "nonce-bad",
				TypeUrl:     xdsPolicyTypeURL,
				Resources: []*anypb.Any{{
					TypeUrl: "type.googleapis.com/does.not.Exist",
					Value:   []byte("garbage"),
				}},
			}); err != nil {
				return err
			}
			nack, err := srv.recv(stream)
			if err != nil {
				return err
			}
			nackReceived <- nack
			<-stream.Context().Done()
			return stream.Context().Err()
		},
	}

	m := newTestManager(t, startFakeADSServer(t, srv))
	m.initialSyncTimeout = 5 * time.Second
	start := time.Now()
	require.NoError(t, m.Start())
	t.Cleanup(func() { require.NoError(t, m.Stop()) })
	assert.Less(t, time.Since(start), time.Second, "Start must unblock immediately when the initial revision is NACKed")

	var nack *discoveryv3.DiscoveryRequest
	select {
	case nack = <-nackReceived:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for NACK")
	}

	require.NotNil(t, nack.GetErrorDetail(), "an undecodable resource must be NACKed")
	assert.Contains(t, nack.GetErrorDetail().GetMessage(), "does.not.Exist")
	assert.Equal(t, "nonce-bad", nack.GetResponseNonce())
	assert.Equal(t, []string{testResourceName}, nack.GetResourceNames(), "a NACK must restate the subscription")
	assert.Empty(t, nack.GetVersionInfo(), "NACK reports the last applied version, which is none")

	// A rejected response must not become the active policy set.
	assert.Nil(t, ActivePolicySet())
}

func TestXDSPolicyManager_InitialNACKClearsStaleActivePolicySet(t *testing.T) {
	registerDummyDriverForTest(t)
	resetActivePolicySet(t)

	// Simulate a stale ActivePolicySet left over from a previous in-process manager.
	SetActivePolicySet(&PolicySet{
		RevisionID: "stale-rev",
		Policies: map[string]*PolicySetEntry{
			"stale-policy": {},
		},
		ReceivedAt: time.Now(),
	})

	srv := &fakeADSServer{streamOpened: make(chan struct{}, 8)}
	srv.handlers = []func(discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error{
		func(stream discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error {
			if _, err := srv.recv(stream); err != nil {
				return err
			}
			// Send an invalid initial TelemetryCollector (missing policy_set_revision with a policy).
			badCollector, err := anypb.New(&xdsv1.TelemetryCollector{
				Policies: []*anypb.Any{policyPayloadAny(t, "bad-policy")},
			})
			if err != nil {
				return err
			}
			if err := stream.Send(&discoveryv3.DiscoveryResponse{
				VersionInfo: "rev-bad",
				Nonce:       "nonce-bad",
				TypeUrl:     xdsPolicyTypeURL,
				Resources:   []*anypb.Any{badCollector},
			}); err != nil {
				return err
			}
			<-stream.Context().Done()
			return stream.Context().Err()
		},
	}

	m := newTestManager(t, startFakeADSServer(t, srv))
	m.initialSyncTimeout = 5 * time.Second
	start := time.Now()
	require.NoError(t, m.Start())
	t.Cleanup(func() { require.NoError(t, m.Stop()) })
	assert.Less(t, time.Since(start), time.Second, "Start must unblock immediately on an invalid initial revision")

	active := ActivePolicySet()
	require.NotNil(t, active)
	assert.Empty(t, active.Policies, "initial NACK with no cached revision must clear any stale ActivePolicySet")
}

// A TelemetryCollector manifest is validated atomically: if any policy fails to
// decode or compile, the entire revision is NACKed and the previous valid
// PolicySet remains active.
func TestXDSPolicyManager_NACKsRevisionWithPartiallyInvalidPolicies(t *testing.T) {
	registerDummyDriverForTest(t)
	resetActivePolicySet(t)

	ackReceived := make(chan *discoveryv3.DiscoveryRequest, 1)
	nackReceived := make(chan *discoveryv3.DiscoveryRequest, 1)

	srv := &fakeADSServer{streamOpened: make(chan struct{}, 8)}
	srv.handlers = []func(discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error{
		func(stream discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error {
			if _, err := srv.recv(stream); err != nil {
				return err
			}
			// First deliver a valid revision so there is a cached PolicySet.
			if err := stream.Send(&discoveryv3.DiscoveryResponse{
				VersionInfo: "rev-1",
				Nonce:       "nonce-1",
				TypeUrl:     xdsPolicyTypeURL,
				Resources:   []*anypb.Any{policyResource(t, "baseline-filter", "rev-1")},
			}); err != nil {
				return err
			}
			ack, err := srv.recv(stream)
			if err != nil {
				return err
			}
			ackReceived <- ack

			// Next send a revision with one valid policy and one undecodable policy.
			if err := stream.Send(&discoveryv3.DiscoveryResponse{
				VersionInfo: "rev-partial",
				Nonce:       "nonce-partial",
				TypeUrl:     xdsPolicyTypeURL,
				Resources: []*anypb.Any{
					collectorResource(t, "rev-partial",
						policyPayloadAny(t, "log-filter"),
						&anypb.Any{
							TypeUrl: "type.googleapis.com/does.not.Exist",
							Value:   []byte("garbage"),
						},
					),
				},
			}); err != nil {
				return err
			}
			nack, err := srv.recv(stream)
			if err != nil {
				return err
			}
			nackReceived <- nack
			<-stream.Context().Done()
			return stream.Context().Err()
		},
	}

	m := newTestManager(t, startFakeADSServer(t, srv))
	require.NoError(t, m.Start())
	t.Cleanup(func() { require.NoError(t, m.Stop()) })

	select {
	case ack := <-ackReceived:
		require.Nil(t, ack.GetErrorDetail())
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for initial ACK")
	}

	var nack *discoveryv3.DiscoveryRequest
	select {
	case nack = <-nackReceived:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for NACK")
	}

	require.NotNil(t, nack.GetErrorDetail(), "a revision with any invalid policy must be NACKed atomically")
	assert.Contains(t, nack.GetErrorDetail().GetMessage(), "does.not.Exist")
	assert.Equal(t, "rev-1", nack.GetVersionInfo(), "NACK must report the previously accepted version")
	assert.Equal(t, "nonce-partial", nack.GetResponseNonce())

	// The previously active PolicySet must remain intact.
	active := ActivePolicySet()
	require.NotNil(t, active)
	assert.Equal(t, "rev-1", active.RevisionID)
	assert.Contains(t, active.Policies, "baseline-filter")
	assert.NotContains(t, active.Policies, "log-filter")
}

func TestXDSPolicyManager_Lifecycle(t *testing.T) {
	srv := &fakeADSServer{streamOpened: make(chan struct{}, 8)}
	m := newTestManager(t, startFakeADSServer(t, srv))

	// Stop before Start is a no-op.
	require.NoError(t, m.Stop())

	require.NoError(t, m.Start())

	// Start is idempotent: a second call is rejected rather than leaking the
	// first connection and goroutine.
	require.ErrorIs(t, m.Start(), ErrXDSAlreadyStarted)

	// Wait until the stream is actually up so Stop races with a live loop.
	select {
	case <-srv.streamOpened:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the stream to open")
	}

	require.NoError(t, m.Stop())
	// Stop is idempotent too.
	require.NoError(t, m.Stop())

	// After a clean Stop the manager can be restarted.
	require.NoError(t, m.Start())
	require.NoError(t, m.Stop())
}

// TestXDSPolicyManager_ConcurrentStop asserts that every caller of Stop waits
// for the stream loop to exit, not just whichever one won the race to cancel it.
func TestXDSPolicyManager_ConcurrentStop(t *testing.T) {
	srv := &fakeADSServer{streamOpened: make(chan struct{}, 8)}
	m := newTestManager(t, startFakeADSServer(t, srv))

	require.NoError(t, m.Start())
	select {
	case <-srv.streamOpened:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the stream to open")
	}

	const stoppers = 4
	var wg sync.WaitGroup
	wg.Add(stoppers)
	for range stoppers {
		go func() {
			defer wg.Done()
			assert.NoError(t, m.Stop())
		}()
	}
	wg.Wait()

	// Every Stop has returned, so the loop is guaranteed to be finished and the
	// manager is safe to restart.
	require.NoError(t, m.Start())
	require.NoError(t, m.Stop())
}

// activePolicyNames returns the names in the active policy set, or nil if there
// is no active set.
func activePolicyNames(t *testing.T) []string {
	t.Helper()
	ps := ActivePolicySet()
	if ps == nil {
		return nil
	}
	names := make([]string, 0, len(ps.Policies))
	for name := range ps.Policies {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// TestXDSPolicyManager_IgnoresUnrelatedResourceType asserts that a response for
// a resource type we never subscribed to cannot disturb the active policy set.
// An ADS stream is multiplexed, so unrelated responses are expected traffic; an
// empty one previously cleared every policy and was ACKed.
func TestXDSPolicyManager_IgnoresUnrelatedResourceType(t *testing.T) {
	registerDummyDriverForTest(t)
	resetActivePolicySet(t)

	responded := make(chan *discoveryv3.DiscoveryRequest, 4)
	unrelatedSent := make(chan struct{})
	// Closed once the test has observed the rev-1 policy set. Without this
	// gate the server races ahead to rev-3 and the "log-filter" assertion
	// below can observe the replacement instead.
	firstAsserted := make(chan struct{})

	srv := &fakeADSServer{streamOpened: make(chan struct{}, 8)}
	srv.handlers = []func(discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error{
		func(stream discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error {
			if _, err := srv.recv(stream); err != nil {
				return err
			}

			// Establish a policy we can watch for damage.
			if err := stream.Send(&discoveryv3.DiscoveryResponse{
				VersionInfo: "rev-1", Nonce: "n1", TypeUrl: xdsPolicyTypeURL,
				Resources: []*anypb.Any{policyResource(t, "log-filter", "rev-1")},
			}); err != nil {
				return err
			}
			ack, err := srv.recv(stream)
			if err != nil {
				return err
			}
			responded <- ack
			<-firstAsserted

			// An unrelated, empty response: the shape that used to wipe policies.
			if err := stream.Send(&discoveryv3.DiscoveryResponse{
				VersionInfo: "rev-2", Nonce: "n2",
				TypeUrl:   "type.googleapis.com/envoy.config.listener.v3.Listener",
				Resources: nil,
			}); err != nil {
				return err
			}
			close(unrelatedSent)

			// Then a real update, which must still be processed normally. Its
			// arrival proves the unrelated response was handled (ignored) first.
			if err := stream.Send(&discoveryv3.DiscoveryResponse{
				VersionInfo: "rev-3", Nonce: "n3", TypeUrl: xdsPolicyTypeURL,
				Resources: []*anypb.Any{policyResource(t, "trace-filter", "rev-3")},
			}); err != nil {
				return err
			}
			ack3, err := srv.recv(stream)
			if err != nil {
				return err
			}
			responded <- ack3

			<-stream.Context().Done()
			return stream.Context().Err()
		},
	}

	m := newTestManager(t, startFakeADSServer(t, srv))
	require.NoError(t, m.Start())
	t.Cleanup(func() { require.NoError(t, m.Stop()) })

	first := <-responded
	require.Equal(t, "rev-1", first.GetVersionInfo())
	require.Eventually(t, func() bool {
		return assert.ObjectsAreEqual([]string{"log-filter"}, activePolicyNames(t))
	}, 5*time.Second, time.Millisecond)
	close(firstAsserted)

	<-unrelatedSent

	// The next response we get back must be the ACK for rev-3, never one for
	// rev-2: the unrelated response is ignored without a reply.
	third := <-responded
	assert.Equal(t, "rev-3", third.GetVersionInfo(), "the unrelated response must not be ACKed")

	// rev-2 never touched the policy set; rev-3 replaced it as normal.
	require.Eventually(t, func() bool {
		return assert.ObjectsAreEqual([]string{"trace-filter"}, activePolicyNames(t))
	}, 5*time.Second, time.Millisecond)
	assert.Equal(t, "rev-3", ActivePolicySet().RevisionID)
}

// TestXDSPolicyManager_SkipsAlreadyAppliedRevision asserts that a repeat of the
// revision we are already running is ACKed but not re-applied.
func TestXDSPolicyManager_SkipsAlreadyAppliedRevision(t *testing.T) {
	registerDummyDriverForTest(t)
	resetActivePolicySet(t)

	responded := make(chan *discoveryv3.DiscoveryRequest, 4)

	srv := &fakeADSServer{streamOpened: make(chan struct{}, 8)}
	srv.handlers = []func(discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error{
		func(stream discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error {
			if _, err := srv.recv(stream); err != nil {
				return err
			}
			if err := stream.Send(&discoveryv3.DiscoveryResponse{
				VersionInfo: "rev-1", Nonce: "n1", TypeUrl: xdsPolicyTypeURL,
				Resources: []*anypb.Any{policyResource(t, "log-filter", "rev-1")},
			}); err != nil {
				return err
			}
			ack, err := srv.recv(stream)
			if err != nil {
				return err
			}
			responded <- ack

			// Same version, different content. The version is the control
			// plane's identity for a revision, so this must not be applied.
			if err := stream.Send(&discoveryv3.DiscoveryResponse{
				VersionInfo: "rev-1", Nonce: "n2", TypeUrl: xdsPolicyTypeURL,
				Resources: []*anypb.Any{policyResource(t, "different-policy", "rev-1")},
			}); err != nil {
				return err
			}
			ack2, err := srv.recv(stream)
			if err != nil {
				return err
			}
			responded <- ack2

			<-stream.Context().Done()
			return stream.Context().Err()
		},
	}

	m := newTestManager(t, startFakeADSServer(t, srv))
	require.NoError(t, m.Start())
	t.Cleanup(func() { require.NoError(t, m.Stop()) })

	<-responded
	require.Eventually(t, func() bool {
		return assert.ObjectsAreEqual([]string{"log-filter"}, activePolicyNames(t))
	}, 5*time.Second, time.Millisecond)

	// The repeat is still answered, so the control plane is not left waiting.
	repeat := <-responded
	assert.Equal(t, "rev-1", repeat.GetVersionInfo())
	assert.Equal(t, "n2", repeat.GetResponseNonce())
	assert.Nil(t, repeat.GetErrorDetail())

	// ...but the policy set was not rebuilt from it.
	assert.Equal(t, []string{"log-filter"}, activePolicyNames(t))
}

// TestXDSPolicyManager_EmptyRevisionClearsPolicies documents the deliberate
// counterpart to the filter above: an empty revision for *our own* type really
// does mean "drop everything", and is applied.
func TestXDSPolicyManager_EmptyRevisionClearsPolicies(t *testing.T) {
	registerDummyDriverForTest(t)
	resetActivePolicySet(t)

	responded := make(chan *discoveryv3.DiscoveryRequest, 4)
	firstAsserted := make(chan struct{})
	secondAsserted := make(chan struct{})

	srv := &fakeADSServer{streamOpened: make(chan struct{}, 8)}
	srv.handlers = []func(discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error{
		func(stream discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error {
			if _, err := srv.recv(stream); err != nil {
				return err
			}
			if err := stream.Send(&discoveryv3.DiscoveryResponse{
				VersionInfo: "rev-1", Nonce: "n1", TypeUrl: xdsPolicyTypeURL,
				Resources: []*anypb.Any{policyResource(t, "log-filter", "rev-1")},
			}); err != nil {
				return err
			}
			ack, err := srv.recv(stream)
			if err != nil {
				return err
			}
			responded <- ack
			select {
			case <-firstAsserted:
			case <-stream.Context().Done():
				return stream.Context().Err()
			}

			if err := stream.Send(&discoveryv3.DiscoveryResponse{
				VersionInfo: "rev-2", Nonce: "n2", TypeUrl: xdsPolicyTypeURL,
				Resources: nil,
			}); err != nil {
				return err
			}
			ack2, err := srv.recv(stream)
			if err != nil {
				return err
			}
			responded <- ack2
			select {
			case <-secondAsserted:
			case <-stream.Context().Done():
				return stream.Context().Err()
			}

			// Roll back to rev-1 after the empty revision; must be re-applied rather than skipped.
			if err := stream.Send(&discoveryv3.DiscoveryResponse{
				VersionInfo: "rev-1", Nonce: "n3", TypeUrl: xdsPolicyTypeURL,
				Resources: []*anypb.Any{policyResource(t, "log-filter", "rev-1")},
			}); err != nil {
				return err
			}
			ack3, err := srv.recv(stream)
			if err != nil {
				return err
			}
			responded <- ack3

			<-stream.Context().Done()
			return stream.Context().Err()
		},
	}

	m := newTestManager(t, startFakeADSServer(t, srv))
	require.NoError(t, m.Start())
	t.Cleanup(func() { require.NoError(t, m.Stop()) })

	<-responded
	require.Eventually(t, func() bool {
		return assert.ObjectsAreEqual([]string{"log-filter"}, activePolicyNames(t))
	}, 5*time.Second, time.Millisecond)
	close(firstAsserted)

	cleared := <-responded
	assert.Equal(t, "rev-2", cleared.GetVersionInfo())
	assert.Nil(t, cleared.GetErrorDetail())
	require.Eventually(t, func() bool {
		return len(activePolicyNames(t)) == 0
	}, 5*time.Second, time.Millisecond, "an empty revision for our own type clears the policy set")
	close(secondAsserted)

	rollback := <-responded
	assert.Equal(t, "rev-1", rollback.GetVersionInfo())
	assert.Equal(t, "n3", rollback.GetResponseNonce())
	assert.Nil(t, rollback.GetErrorDetail())
	require.Eventually(t, func() bool {
		return assert.ObjectsAreEqual([]string{"log-filter"}, activePolicyNames(t))
	}, 5*time.Second, time.Millisecond, "rolling back to a prior version after an empty revision must re-apply policies")
}

// TestXDSPolicyManager_EmptyTelemetryCollectorACKsAndReleasesStart asserts that
// a TelemetryCollector with an unset policy_set_revision and no policies (which
// the control plane sends when a fleet has no active rollout) is treated as a
// valid empty revision: it is ACKed, clears any previously active policies, and
// releases Start immediately.
func TestXDSPolicyManager_EmptyTelemetryCollectorACKsAndReleasesStart(t *testing.T) {
	registerDummyDriverForTest(t)
	resetActivePolicySet(t)

	emptyCollectorAny, err := anypb.New(&xdsv1.TelemetryCollector{})
	require.NoError(t, err)

	responded := make(chan *discoveryv3.DiscoveryRequest, 4)
	firstAsserted := make(chan struct{})
	secondAsserted := make(chan struct{})

	srv := &fakeADSServer{streamOpened: make(chan struct{}, 8)}
	srv.handlers = []func(discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error{
		func(stream discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error {
			if _, err := srv.recv(stream); err != nil {
				return err
			}
			// Initial response is an empty TelemetryCollector (no rollout).
			if err := stream.Send(&discoveryv3.DiscoveryResponse{
				VersionInfo: "v1", Nonce: "n1", TypeUrl: xdsPolicyTypeURL,
				Resources: []*anypb.Any{emptyCollectorAny},
			}); err != nil {
				return err
			}
			ack1, err := srv.recv(stream)
			if err != nil {
				return err
			}
			responded <- ack1
			<-firstAsserted

			// Next, a real policy rollout lands.
			if err := stream.Send(&discoveryv3.DiscoveryResponse{
				VersionInfo: "v2", Nonce: "n2", TypeUrl: xdsPolicyTypeURL,
				Resources: []*anypb.Any{policyResource(t, "log-filter", "rev-2")},
			}); err != nil {
				return err
			}
			ack2, err := srv.recv(stream)
			if err != nil {
				return err
			}
			responded <- ack2
			<-secondAsserted

			// Finally, the fleet returns to an empty TelemetryCollector.
			if err := stream.Send(&discoveryv3.DiscoveryResponse{
				VersionInfo: "v3", Nonce: "n3", TypeUrl: xdsPolicyTypeURL,
				Resources: []*anypb.Any{emptyCollectorAny},
			}); err != nil {
				return err
			}
			ack3, err := srv.recv(stream)
			if err != nil {
				return err
			}
			responded <- ack3

			<-stream.Context().Done()
			return stream.Context().Err()
		},
	}

	m := newTestManager(t, startFakeADSServer(t, srv))
	m.initialSyncTimeout = 5 * time.Second

	start := time.Now()
	require.NoError(t, m.Start())
	elapsed := time.Since(start)
	t.Cleanup(func() { require.NoError(t, m.Stop()) })

	assert.Less(t, elapsed, m.initialSyncTimeout/2,
		"Start must return as soon as the empty TelemetryCollector is ACKed")

	ack1 := <-responded
	assert.Equal(t, "v1", ack1.GetVersionInfo())
	assert.Equal(t, "n1", ack1.GetResponseNonce())
	assert.Nil(t, ack1.GetErrorDetail(), "an empty TelemetryCollector must be ACKed, not NACKed")
	require.Eventually(t, func() bool {
		return ActivePolicySet() != nil && ActivePolicySet().RevisionID == "v1"
	}, 5*time.Second, time.Millisecond)
	assert.Empty(t, activePolicyNames(t))
	close(firstAsserted)

	ack2 := <-responded
	assert.Equal(t, "v2", ack2.GetVersionInfo())
	assert.Nil(t, ack2.GetErrorDetail())
	require.Eventually(t, func() bool {
		return assert.ObjectsAreEqual([]string{"log-filter"}, activePolicyNames(t))
	}, 5*time.Second, time.Millisecond)
	close(secondAsserted)

	ack3 := <-responded
	assert.Equal(t, "v3", ack3.GetVersionInfo())
	assert.Equal(t, "n3", ack3.GetResponseNonce())
	assert.Nil(t, ack3.GetErrorDetail())
	require.Eventually(t, func() bool {
		return ActivePolicySet() != nil && ActivePolicySet().RevisionID == "v3"
	}, 5*time.Second, time.Millisecond)
	assert.Empty(t, activePolicyNames(t), "an empty TelemetryCollector must clear the active policy set")
}

// TestXDSPolicyManager_StartWaitsForInitialPolicySet asserts the contract the
// provider depends on: by the time Start returns, the first revision the control
// plane served is already active. The provider evaluates the active set
// immediately after Start, so a fire-and-forget Start would race it and silently
// come up on built-in policies even though the control plane was reachable.
func TestXDSPolicyManager_StartWaitsForInitialPolicySet(t *testing.T) {
	registerDummyDriverForTest(t)
	resetActivePolicySet(t)

	srv := &fakeADSServer{streamOpened: make(chan struct{}, 8)}
	srv.handlers = []func(discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error{
		func(stream discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error {
			if _, err := srv.recv(stream); err != nil {
				return err
			}
			// A control plane that answers instantly would let a broken Start
			// pass by luck, so make it visibly slow.
			time.Sleep(50 * time.Millisecond)
			if err := stream.Send(&discoveryv3.DiscoveryResponse{
				VersionInfo: "rev-1", Nonce: "n1", TypeUrl: xdsPolicyTypeURL,
				Resources: []*anypb.Any{policyResource(t, "log-filter", "rev-1")},
			}); err != nil {
				return err
			}
			<-stream.Context().Done()
			return stream.Context().Err()
		},
	}

	m := newTestManager(t, startFakeADSServer(t, srv))
	// Far longer than the server takes, so a Start that returns quickly proves
	// it was released by the revision landing rather than by the wait expiring.
	m.initialSyncTimeout = 10 * time.Second

	start := time.Now()
	require.NoError(t, m.Start())
	elapsed := time.Since(start)
	t.Cleanup(func() { require.NoError(t, m.Stop()) })

	assert.Equal(t, []string{"log-filter"}, activePolicyNames(t),
		"Start must not return before the first revision is applied")
	assert.Less(t, elapsed, m.initialSyncTimeout/2,
		"Start waited out its timeout instead of being released by the first ACK")
}

// TestXDSPolicyManager_StartGivesUpAfterTimeout asserts the wait is bounded. An
// unresponsive control plane must delay collector startup, never block it: Start
// returns nil and the collector comes up on its built-in policies while the
// stream keeps retrying in the background.
func TestXDSPolicyManager_StartGivesUpAfterTimeout(t *testing.T) {
	resetActivePolicySet(t)

	// No handlers, so the server accepts the stream and then says nothing.
	srv := &fakeADSServer{streamOpened: make(chan struct{}, 8)}

	m := newTestManager(t, startFakeADSServer(t, srv))
	m.initialSyncTimeout = 100 * time.Millisecond

	start := time.Now()
	require.NoError(t, m.Start())
	elapsed := time.Since(start)
	t.Cleanup(func() { require.NoError(t, m.Stop()) })

	assert.GreaterOrEqual(t, elapsed, m.initialSyncTimeout, "Start returned before the timeout elapsed")
	assert.Less(t, elapsed, 5*time.Second, "Start blocked well past its timeout")
	assert.Nil(t, ActivePolicySet(), "nothing was served, so nothing should be active")
}

// TestXDSPolicyManager_UnblocksStartOnAuthErrorAndRetries asserts that when the control
// plane rejects the initial stream with PermissionDenied, Start() unblocks
// immediately via ResourceError rather than waiting out initialSyncTimeout,
// while xdsclient continues retrying in the background with exponential backoff.
func TestXDSPolicyManager_UnblocksStartOnAuthErrorAndRetries(t *testing.T) {
	for _, tc := range []struct {
		name       string
		readsFirst bool
	}{
		{name: "server rejects before reading the request", readsFirst: false},
		{name: "server rejects after reading the request", readsFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetActivePolicySet(t)

			srv := &fakeADSServer{streamOpened: make(chan struct{}, 8)}
			srv.handlers = []func(discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error{
				func(stream discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error {
					if tc.readsFirst {
						if _, err := srv.recv(stream); err != nil {
							return err
						}
					}
					return grpcstatus.Error(codes.PermissionDenied, "collector is not authorized for this fleet")
				},
			}

			m := newTestManager(t, startFakeADSServer(t, srv))
			// Long enough that a Start returning early proves the initial error
			// released the wait rather than that the timeout simply expired.
			m.initialSyncTimeout = 10 * time.Second

			start := time.Now()
			require.NoError(t, m.Start())
			elapsed := time.Since(start)
			t.Cleanup(func() { require.NoError(t, m.Stop()) })

			assert.Less(t, elapsed, m.initialSyncTimeout/2,
				"Start must unblock immediately when the initial stream attempt fails")
			require.Eventually(t, func() bool {
				return srv.attemptCount() >= 2
			}, 10*time.Second, 10*time.Millisecond, "xdsclient must continue retrying in the background")
			assert.Nil(t, ActivePolicySet())
		})
	}
}

// TestXDSPolicyManager_StopUnblocksStart asserts that stopping a manager while
// Start is still waiting releases it immediately. Start's wait is released from
// a defer in the stream loop precisely so that shutting down mid-startup does
// not force the caller to sit out the whole initial-sync timeout.
func TestXDSPolicyManager_StopUnblocksStart(t *testing.T) {
	resetActivePolicySet(t)

	// No handlers: the server accepts the stream and then stays silent, so the
	// only thing that can release Start is the Stop below.
	srv := &fakeADSServer{streamOpened: make(chan struct{}, 8)}

	m := newTestManager(t, startFakeADSServer(t, srv))
	m.initialSyncTimeout = 30 * time.Second

	go func() {
		// Wait until the loop is actually up, so Stop cannot land before Start
		// has registered its cancel func and turn into a no-op.
		<-srv.streamOpened
		assert.NoError(t, m.Stop())
	}()

	start := time.Now()
	require.NoError(t, m.Start())
	elapsed := time.Since(start)

	assert.Less(t, elapsed, 5*time.Second,
		"Stop must release a waiting Start rather than leave it until the timeout")
}

// TestXDSPolicyManager_AppliesRevisionAfterTimeout asserts that giving up on the
// *wait* does not mean giving up on the *stream*. Start returning early is a
// startup concession, not a teardown: a revision that shows up later must still
// be applied, which is what keeps a collector that booted before its control
// plane from being stuck on built-in policies forever.
func TestXDSPolicyManager_AppliesRevisionAfterTimeout(t *testing.T) {
	registerDummyDriverForTest(t)
	resetActivePolicySet(t)

	responded := make(chan *discoveryv3.DiscoveryRequest, 2)

	srv := &fakeADSServer{streamOpened: make(chan struct{}, 8)}
	srv.handlers = []func(discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error{
		func(stream discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error {
			if _, err := srv.recv(stream); err != nil {
				return err
			}
			// Deliberately slower than the manager is willing to wait.
			time.Sleep(300 * time.Millisecond)
			if err := stream.Send(&discoveryv3.DiscoveryResponse{
				VersionInfo: "rev-late", Nonce: "n1", TypeUrl: xdsPolicyTypeURL,
				Resources: []*anypb.Any{policyResource(t, "late-filter", "rev-late")},
			}); err != nil {
				return err
			}
			ack, err := srv.recv(stream)
			if err != nil {
				return err
			}
			responded <- ack

			<-stream.Context().Done()
			return stream.Context().Err()
		},
	}

	m := newTestManager(t, startFakeADSServer(t, srv))
	m.initialSyncTimeout = 50 * time.Millisecond

	require.NoError(t, m.Start())
	t.Cleanup(func() { require.NoError(t, m.Stop()) })

	// Start gave up before the control plane answered, so the collector came up
	// on built-in policies.
	require.Nil(t, ActivePolicySet(), "the revision cannot have arrived this early")

	// The stream stayed open, so the late revision still lands and is ACKed.
	select {
	case ack := <-responded:
		assert.Equal(t, "rev-late", ack.GetVersionInfo())
		assert.Nil(t, ack.GetErrorDetail(), "the late revision should be ACKed, not NACKed")
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the late revision to be applied")
	}
	require.Eventually(t, func() bool {
		return assert.ObjectsAreEqual([]string{"late-filter"}, activePolicyNames(t))
	}, 5*time.Second, time.Millisecond)
}

// TestXDSPolicyManager_StopDoesNotHangWhenStartRaces pins the fix for a
// deadlock: Stop used to clear the manager's cancel func and then wait on a
// WaitGroup shared by every generation of the stream loop. A Start landing in
// that window saw a cleared cancel, concluded nothing was running, and launched
// a fresh loop with an uncancelled context -- which the in-flight Wait then
// blocked on forever.
//
// Stop now waits only on the loop it cancelled, and a racing Start is turned
// away instead of starting a second one.
func TestXDSPolicyManager_StopDoesNotHangWhenStartRaces(t *testing.T) {
	resetActivePolicySet(t)

	// Repeated because the window is small: a single pass can easily have Start
	// take mu before Stop and never exercise the interleaving at all.
	for i := range 20 {
		srv := &fakeADSServer{streamOpened: make(chan struct{}, 8)}
		m := newTestManager(t, startFakeADSServer(t, srv))

		require.NoError(t, m.Start())
		select {
		case <-srv.streamOpened:
		case <-time.After(10 * time.Second):
			t.Fatalf("iteration %d: timed out waiting for the stream to open", i)
		}

		startDone := make(chan error, 1)
		stopDone := make(chan error, 1)
		go func() { startDone <- m.Start() }()
		go func() { stopDone <- m.Stop() }()

		select {
		case err := <-stopDone:
			assert.NoError(t, err)
		case <-time.After(10 * time.Second):
			t.Fatalf("iteration %d: Stop deadlocked against a concurrent Start", i)
		}
		select {
		case err := <-startDone:
			// Either outcome is correct. Whichever took mu first decides: a
			// Start that got there before Stop started a loop, and one that got
			// there after was told a loop is still being torn down.
			if err != nil {
				assert.ErrorIs(t, err, ErrXDSAlreadyStarted)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("iteration %d: Start never returned", i)
		}

		require.NoError(t, m.Stop())
	}
}

// TestXDSPolicyManager_RestartableAfterTerminalAuthError asserts that when the
// initial stream fails with PermissionDenied, Start() unblocks immediately while
// xdsclient continues retrying in the background, and the manager can be
// cleanly stopped and started again.
func TestXDSPolicyManager_RestartableAfterTerminalAuthError(t *testing.T) {
	resetActivePolicySet(t)

	srv := &fakeADSServer{streamOpened: make(chan struct{}, 8)}
	srv.handlers = []func(discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error{
		func(stream discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error {
			if _, err := srv.recv(stream); err != nil {
				return err
			}
			return grpcstatus.Error(codes.PermissionDenied, "collector is not authorized for this fleet")
		},
	}

	m := newTestManager(t, startFakeADSServer(t, srv))
	m.initialSyncTimeout = 10 * time.Second

	start := time.Now()
	require.NoError(t, m.Start())
	elapsed := time.Since(start)
	t.Cleanup(func() { require.NoError(t, m.Stop()) })

	assert.Less(t, elapsed, m.initialSyncTimeout/2,
		"Start must unblock immediately when the initial stream attempt fails")

	require.Eventually(t, func() bool {
		return srv.attemptCount() >= 2
	}, 10*time.Second, 10*time.Millisecond,
		"xdsclient must continue retrying in the background")

	require.NoError(t, m.Stop())
	assert.NoError(t, m.Start(), "the manager must be startable after Stop following a terminal auth error")
}

// TestXDSPolicyManager_DebugProtoJSONAndAppliedPolicyLogging verifies that at
// DEBUG level every outgoing DiscoveryRequest (initial, ACK, NACK), incoming
// DiscoveryResponse, and decoded TelemetryCollector is logged as single-line
// protojson, and that applying a policy set emits an INFO log entry.
func TestXDSPolicyManager_DebugProtoJSONAndAppliedPolicyLogging(t *testing.T) {
	registerDummyDriverForTest(t)
	resetActivePolicySet(t)

	nackReceived := make(chan *discoveryv3.DiscoveryRequest, 1)

	srv := &fakeADSServer{streamOpened: make(chan struct{}, 8)}
	srv.handlers = []func(discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error{
		func(stream discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error {
			// 1. Receive initial DiscoveryRequest.
			if _, err := srv.recv(stream); err != nil {
				return err
			}
			// 2. Send a valid DiscoveryResponse (rev-1) and receive ACK.
			if err := stream.Send(&discoveryv3.DiscoveryResponse{
				VersionInfo: "rev-1",
				Nonce:       "nonce-1",
				TypeUrl:     xdsPolicyTypeURL,
				Resources:   []*anypb.Any{policyResource(t, "log-filter", "rev-1")},
			}); err != nil {
				return err
			}
			if _, err := srv.recv(stream); err != nil {
				return err
			}
			// 3. Send a DiscoveryResponse with an undecodable Any (rev-bad) and receive NACK.
			if err := stream.Send(&discoveryv3.DiscoveryResponse{
				VersionInfo: "rev-bad",
				Nonce:       "nonce-2",
				TypeUrl:     xdsPolicyTypeURL,
				Resources: []*anypb.Any{{
					TypeUrl: "type.googleapis.com/does.not.Exist",
					Value:   []byte("garbage"),
				}},
			}); err != nil {
				return err
			}
			nack, err := srv.recv(stream)
			if err != nil {
				return err
			}
			nackReceived <- nack
			<-stream.Context().Done()
			return stream.Context().Err()
		},
	}

	core, logs := observer.New(zapcore.DebugLevel)
	m := newTestManager(t, startFakeADSServer(t, srv))
	m.logger = zap.New(core)

	require.NoError(t, m.Start())
	t.Cleanup(func() { require.NoError(t, m.Stop()) })

	select {
	case nack := <-nackReceived:
		require.NotNil(t, nack.GetErrorDetail())
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for NACK")
	}
	require.NoError(t, m.Stop())

	reqLogs := logs.FilterMessage("xDS DiscoveryRequest sent").All()
	require.Len(t, reqLogs, 3, "expected 3 outgoing DiscoveryRequest debug logs (initial, ack, nack)")

	parseJSONMap := func(t *testing.T, raw string) map[string]any {
		t.Helper()
		assert.False(t, strings.Contains(raw, "\n"), "protojson log field must be single-line")
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(raw), &m))
		return m
	}

	// Initial request log.
	assert.Equal(t, zapcore.DebugLevel, reqLogs[0].Level)
	assert.Equal(t, "initial", reqLogs[0].ContextMap()["kind"])
	assert.Equal(t, "", reqLogs[0].ContextMap()["version"])
	initialJSON, _ := reqLogs[0].ContextMap()["discovery_request"].(string)
	initialMap := parseJSONMap(t, initialJSON)
	assert.Equal(t, "", initialMap["version_info"])
	nodeMap, _ := initialMap["node"].(map[string]any)
	assert.Equal(t, "projects/my-project/locations/"+testRegion+"/fleets/fleet-1", nodeMap["id"])
	assert.Equal(t, "fleet-1", nodeMap["cluster"])
	metaMap, _ := nodeMap["metadata"].(map[string]any)
	assert.Equal(t, "my-project", metaMap["gcp.project_id"])

	// ACK request log.
	assert.Equal(t, zapcore.DebugLevel, reqLogs[1].Level)
	assert.Equal(t, "ack", reqLogs[1].ContextMap()["kind"])
	assert.Equal(t, "rev-1", reqLogs[1].ContextMap()["version"])
	assert.Equal(t, "nonce-1", reqLogs[1].ContextMap()["response_nonce"])
	ackJSON, _ := reqLogs[1].ContextMap()["discovery_request"].(string)
	ackMap := parseJSONMap(t, ackJSON)
	assert.Equal(t, "rev-1", ackMap["version_info"])
	assert.Equal(t, "nonce-1", ackMap["response_nonce"])

	// NACK request log.
	assert.Equal(t, zapcore.DebugLevel, reqLogs[2].Level)
	assert.Equal(t, "nack", reqLogs[2].ContextMap()["kind"])
	assert.Equal(t, "rev-1", reqLogs[2].ContextMap()["version"])
	assert.Equal(t, "nonce-2", reqLogs[2].ContextMap()["response_nonce"])
	nackJSON, _ := reqLogs[2].ContextMap()["discovery_request"].(string)
	nackMap := parseJSONMap(t, nackJSON)
	assert.Equal(t, "nonce-2", nackMap["response_nonce"])
	errDetailMap, _ := nackMap["error_detail"].(map[string]any)
	require.NotNil(t, errDetailMap)
	assert.Contains(t, errDetailMap["message"], "does.not.Exist")

	// Incoming DiscoveryResponse debug logs.
	respLogs := logs.FilterMessage("xDS DiscoveryResponse received").All()
	require.Len(t, respLogs, 2, "expected 2 incoming DiscoveryResponse debug logs")
	for _, entry := range respLogs {
		assert.Equal(t, zapcore.DebugLevel, entry.Level)
	}
	resp0JSON, _ := respLogs[0].ContextMap()["discovery_response"].(string)
	resp0Map := parseJSONMap(t, resp0JSON)
	assert.Equal(t, "rev-1", resp0Map["version_info"])
	assert.Contains(t, resp0JSON, "projects/my-project/locations/global/policySets/fleet-1/revisions/rev-1")
	assert.Contains(t, resp0JSON, "log-filter")

	resp1JSON, _ := respLogs[1].ContextMap()["discovery_response"].(string)
	resp1Map := parseJSONMap(t, resp1JSON)
	assert.Equal(t, "rev-bad", resp1Map["version_info"])
	assert.NotEmpty(t, resp1Map["marshal_error"])

	// Decoded TelemetryCollector debug log.
	decodedLogs := logs.FilterMessage("Decoded xDS TelemetryCollector").All()
	require.Len(t, decodedLogs, 1)
	assert.Equal(t, zapcore.DebugLevel, decodedLogs[0].Level)
	assert.Equal(t, "rev-1", decodedLogs[0].ContextMap()["version"])
	assert.Equal(t, "projects/my-project/locations/global/policySets/fleet-1/revisions/rev-1", decodedLogs[0].ContextMap()["policy_set_revision"])
	assert.EqualValues(t, 1, decodedLogs[0].ContextMap()["policy_count"])
	assert.Equal(t, []any{"log-filter"}, decodedLogs[0].ContextMap()["policy_ids"])

	// Applied xDS policy set INFO log.
	appliedLogs := logs.FilterMessage("Applied xDS policy set").All()
	require.Len(t, appliedLogs, 1)
	assert.Equal(t, zapcore.InfoLevel, appliedLogs[0].Level)
	assert.Equal(t, "rev-1", appliedLogs[0].ContextMap()["version"])
	assert.Equal(t, "projects/my-project/locations/global/policySets/fleet-1/revisions/rev-1", appliedLogs[0].ContextMap()["policy_set_revision"])
	assert.EqualValues(t, 1, appliedLogs[0].ContextMap()["policies_loaded"])
	assert.NotContains(t, appliedLogs[0].ContextMap(), "policies_skipped")
}

func registerLogFilterProtoDriverForTest(t *testing.T) chan *policyv1.LogFilterPolicy {
	t.Helper()
	loaded := make(chan *policyv1.LogFilterPolicy, 4)
	driver := ProtoDriver[*policyv1.LogFilterPolicy]{
		New: func(pb *policyv1.LogFilterPolicy) (Policy, error) {
			loaded <- pb
			return &mockTransformationPolicy{name: pb.GetId(), signals: []Signal{SignalLogs}}, nil
		},
	}
	require.NoError(t, RegisterPolicyDriver("log_filter_test", driver))
	t.Cleanup(func() {
		delete(policyRegistry, "log_filter_test")
		delete(policyProtoRegistry, (&policyv1.LogFilterPolicy{}).ProtoReflect().Descriptor().FullName())
	})
	return loaded
}

func legacyLogFilterPolicyAny(t *testing.T, id string) (*policyv1.LogFilterPolicy, *anypb.Any) {
	t.Helper()
	pb := &policyv1.LogFilterPolicy{
		Id:     id,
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
	wireBytes, err := proto.Marshal(pb)
	require.NoError(t, err)
	return pb, &anypb.Any{
		TypeUrl: "type.googleapis.com/google.telemetry.policy.v1alpha1.LogFilterPolicy",
		Value:   wireBytes,
	}
}

func TestXDSPolicyManager_FallsBackToLegacyV1Alpha1OnInvalidArgument(t *testing.T) {
	loadedProtos := registerLogFilterProtoDriverForTest(t)
	resetActivePolicySet(t)

	const legacyTestResourceName = "xdstp://telemetry-director." + testRegion + ".xds.googleapis.com/google.telemetry.xds.v1alpha1.TelemetryCollector/projects/my-project/fleets/fleet-1/collectors/default"

	wantPolicy, legacyPolicyAny := legacyLogFilterPolicyAny(t, "legacy-log-filter")

	ackReceived := make(chan *discoveryv3.DiscoveryRequest, 1)

	srv := &fakeADSServer{streamOpened: make(chan struct{}, 8)}
	srv.handlers = []func(discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error{
		// Attempt 1: server rejects the v1 subscription with InvalidArgument
		// (matching Traffic Director's response when it only recognizes
		// google.telemetry.xds.v1alpha1.TelemetryCollector).
		func(stream discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error {
			req, err := srv.recv(stream)
			if err != nil {
				return err
			}
			assert.Equal(t, xdsPolicyTypeURL, req.GetTypeUrl())
			assert.Equal(t, []string{testResourceName}, req.GetResourceNames())
			return grpcstatus.Error(codes.InvalidArgument, "Unsupported resource type in Telemetry Director resource name")
		},
		// Attempt 2: client immediately reconnects using legacy v1alpha1
		// type_url and resource_name, receives a v1alpha1 TelemetryCollector
		// wrapping a v1alpha1 LogFilterPolicy Any, decodes it into v1, and ACKs it.
		func(stream discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error {
			req, err := srv.recv(stream)
			if err != nil {
				return err
			}
			assert.Equal(t, legacyXDSPolicyTypeURL, req.GetTypeUrl())
			assert.Equal(t, []string{legacyTestResourceName}, req.GetResourceNames())

			legacyRes := collectorResource(t, "rev-legacy-1", legacyPolicyAny)
			legacyRes.TypeUrl = legacyXDSPolicyTypeURL

			if err := stream.Send(&discoveryv3.DiscoveryResponse{
				VersionInfo: "rev-legacy-1",
				Nonce:       "nonce-legacy-1",
				TypeUrl:     legacyXDSPolicyTypeURL,
				Resources:   []*anypb.Any{legacyRes},
			}); err != nil {
				return err
			}
			ack, err := srv.recv(stream)
			if err != nil {
				return err
			}
			ackReceived <- ack
			<-stream.Context().Done()
			return stream.Context().Err()
		},
	}

	m := newTestManager(t, startFakeADSServer(t, srv))
	// Use a large backoff to verify fallback reconnects immediately without waiting for backoff.
	m.backoffInitial = 10 * time.Second
	m.backoffMax = 10 * time.Second
	m.initialSyncTimeout = 5 * time.Second

	start := time.Now()
	require.NoError(t, m.Start())
	elapsed := time.Since(start)
	t.Cleanup(func() { require.NoError(t, m.Stop()) })

	assert.Less(t, elapsed, m.initialSyncTimeout/2,
		"v1 -> v1alpha1 fallback must complete initial sync before Start times out")

	var ack *discoveryv3.DiscoveryRequest
	select {
	case ack = <-ackReceived:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for legacy v1alpha1 ACK")
	}

	assert.Equal(t, legacyXDSPolicyTypeURL, ack.GetTypeUrl())
	assert.Equal(t, []string{legacyTestResourceName}, ack.GetResourceNames())
	assert.Equal(t, "rev-legacy-1", ack.GetVersionInfo())
	assert.Equal(t, "nonce-legacy-1", ack.GetResponseNonce())
	assert.Nil(t, ack.GetErrorDetail())

	active := ActivePolicySet()
	require.NotNil(t, active)
	assert.Equal(t, "rev-legacy-1", active.RevisionID)
	assert.Contains(t, active.Policies, "legacy-log-filter")

	select {
	case got := <-loadedProtos:
		assert.True(t, proto.Equal(wantPolicy, got), "decoded LogFilterPolicy must match wire-compatible v1alpha1 payload")
	case <-time.After(time.Second):
		t.Fatal("expected ProtoDriver[*policyv1.LogFilterPolicy] to receive decoded legacy policy")
	}

	dump, err := m.DumpResources()
	require.NoError(t, err)
	require.Len(t, dump.GetConfig(), 1)
	require.Len(t, dump.GetConfig()[0].GetGenericXdsConfigs(), 1)
	xdsCfg := dump.GetConfig()[0].GetGenericXdsConfigs()[0]
	assert.Equal(t, legacyXDSPolicyTypeURL, xdsCfg.GetTypeUrl())
	assert.Equal(t, legacyTestResourceName, xdsCfg.GetName())
	assert.Equal(t, "rev-legacy-1", xdsCfg.GetVersionInfo())
	var dumpedCollector xdsv1.TelemetryCollector
	require.NoError(t, proto.Unmarshal(xdsCfg.GetXdsConfig().GetValue(), &dumpedCollector))
	require.Len(t, dumpedCollector.GetPolicies(), 1)
	assert.Equal(t, "type.googleapis.com/google.telemetry.policy.v1.LogFilterPolicy", dumpedCollector.GetPolicies()[0].GetTypeUrl())
}

func TestXDSPolicyManager_V1EnvelopeWithLegacyV1Alpha1Policy(t *testing.T) {
	loadedProtos := registerLogFilterProtoDriverForTest(t)
	resetActivePolicySet(t)

	wantPolicy, legacyPolicyAny := legacyLogFilterPolicyAny(t, "mixed-log-filter")
	ackReceived := make(chan *discoveryv3.DiscoveryRequest, 1)

	srv := &fakeADSServer{streamOpened: make(chan struct{}, 8)}
	srv.handlers = []func(discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error{
		func(stream discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error {
			req, err := srv.recv(stream)
			if err != nil {
				return err
			}
			assert.Equal(t, xdsPolicyTypeURL, req.GetTypeUrl())
			if err := stream.Send(&discoveryv3.DiscoveryResponse{
				VersionInfo: "rev-mixed-1",
				Nonce:       "nonce-mixed-1",
				TypeUrl:     xdsPolicyTypeURL,
				Resources:   []*anypb.Any{collectorResource(t, "rev-mixed-1", legacyPolicyAny)},
			}); err != nil {
				return err
			}
			ack, err := srv.recv(stream)
			if err != nil {
				return err
			}
			ackReceived <- ack
			<-stream.Context().Done()
			return stream.Context().Err()
		},
	}

	m := newTestManager(t, startFakeADSServer(t, srv))
	m.initialSyncTimeout = 5 * time.Second

	require.NoError(t, m.Start())
	t.Cleanup(func() { require.NoError(t, m.Stop()) })

	var ack *discoveryv3.DiscoveryRequest
	select {
	case ack = <-ackReceived:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for ACK on v1 envelope with v1alpha1 policy")
	}

	assert.Equal(t, xdsPolicyTypeURL, ack.GetTypeUrl())
	assert.Equal(t, "rev-mixed-1", ack.GetVersionInfo())
	assert.Nil(t, ack.GetErrorDetail())
	assert.False(t, m.useLegacyXDS())

	active := ActivePolicySet()
	require.NotNil(t, active)
	assert.Contains(t, active.Policies, "mixed-log-filter")

	select {
	case got := <-loadedProtos:
		assert.True(t, proto.Equal(wantPolicy, got))
	case <-time.After(time.Second):
		t.Fatal("expected ProtoDriver[*policyv1.LogFilterPolicy] to receive decoded policy")
	}
}

func TestXDSPolicyManager_DoesNotFallBackAfterV1Response(t *testing.T) {
	registerDummyDriverForTest(t)
	resetActivePolicySet(t)

	reconnectReq := make(chan *discoveryv3.DiscoveryRequest, 1)

	srv := &fakeADSServer{streamOpened: make(chan struct{}, 8)}
	srv.handlers = []func(discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error{
		// Stream 1: server sends a valid v1 response, then closes with InvalidArgument.
		func(stream discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error {
			req, err := srv.recv(stream)
			if err != nil {
				return err
			}
			assert.Equal(t, xdsPolicyTypeURL, req.GetTypeUrl())
			if err := stream.Send(&discoveryv3.DiscoveryResponse{
				VersionInfo: "rev-1",
				Nonce:       "nonce-1",
				TypeUrl:     xdsPolicyTypeURL,
				Resources:   []*anypb.Any{policyResource(t, "v1-policy", "rev-1")},
			}); err != nil {
				return err
			}
			if _, err := srv.recv(stream); err != nil {
				return err
			}
			return grpcstatus.Error(codes.InvalidArgument, "later stream error")
		},
		// Stream 2: client must stay on v1 rather than falling back to v1alpha1.
		func(stream discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error {
			req, err := srv.recv(stream)
			if err != nil {
				return err
			}
			reconnectReq <- req
			<-stream.Context().Done()
			return stream.Context().Err()
		},
	}

	m := newTestManager(t, startFakeADSServer(t, srv))
	m.initialSyncTimeout = 5 * time.Second

	require.NoError(t, m.Start())
	t.Cleanup(func() { require.NoError(t, m.Stop()) })

	var req *discoveryv3.DiscoveryRequest
	select {
	case req = <-reconnectReq:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for v1 reconnect request")
	}

	assert.Equal(t, xdsPolicyTypeURL, req.GetTypeUrl())
	assert.Equal(t, []string{testResourceName}, req.GetResourceNames())
	assert.False(t, m.useLegacyXDS())
}

func TestXDSPolicyManager_UnsupportedRE2FailsOpenWithoutNACK(t *testing.T) {
	resetActivePolicySet(t)

	const driverType = "test_log_transform_re2"
	protoName := (&policyv1.LogTransformPolicy{}).ProtoReflect().Descriptor().FullName()
	require.NoError(t, RegisterPolicyDriver(driverType, ProtoDriver[*policyv1.LogTransformPolicy]{
		Class: PolicyClassTransformation,
		New: func(pb *policyv1.LogTransformPolicy) (Policy, error) {
			var regex string
			if reds := pb.GetRedactions(); len(reds) > 0 {
				regex = reds[0].GetRegex()
			}
			switch regex {
			case "unsupported", "unsupported-alt":
				return nil, ErrPolicyUnsupportedRegex
			case "invalid":
				return nil, errors.New("invalid regex syntax")
			default:
				return &mockTransformationPolicy{name: pb.GetId(), signals: []Signal{SignalLogs}}, nil
			}
		},
	}))
	t.Cleanup(func() {
		delete(policyRegistry, driverType)
		delete(policyProtoRegistry, protoName)
	})

	mustAny := func(id, regex string) *anypb.Any {
		t.Helper()
		pb := &policyv1.LogTransformPolicy{Id: id}
		if regex != "" {
			pb.Redactions = []*policyv1.LogRedaction{
				{Pattern: &policyv1.LogRedaction_Regex{Regex: regex}},
			}
		}
		a, err := anypb.New(pb)
		require.NoError(t, err)
		return a
	}

	responses := make(chan *discoveryv3.DiscoveryRequest, 8)
	rev1Checked := make(chan struct{})
	srv := &fakeADSServer{streamOpened: make(chan struct{}, 8)}
	srv.handlers = []func(discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error{
		func(stream discoveryv3.AggregatedDiscoveryService_StreamAggregatedResourcesServer) error {
			if _, err := srv.recv(stream); err != nil {
				return err
			}
			steps := []struct {
				version  string
				nonce    string
				policies []*anypb.Any
				waitCh   <-chan struct{}
			}{
				// 1. Mixed valid + unsupported RE2 -> ACKed, skipping only the unsupported policy.
				{"rev-1", "n-1", []*anypb.Any{mustAny("valid-policy", ""), mustAny("unsupported-re2", "unsupported")}, rev1Checked},
				// 2. Unsupported RE2 + truly invalid policy -> NACKed atomically, keeping rev-1.
				{"rev-2", "n-2", []*anypb.Any{mustAny("unsupported-re2", "unsupported"), mustAny("invalid-policy", "invalid")}, nil},
				// 3. Unsupported RE2 + valid policy sharing the same ID -> NACKed on conflict.
				{"rev-3", "n-3", []*anypb.Any{mustAny("dup-id", "unsupported"), mustAny("dup-id", "")}, nil},
				// 4. Unsupported RE2 + invalid policy sharing the same ID -> NACKed atomically.
				{"rev-4", "n-4", []*anypb.Any{mustAny("dup-bad", "unsupported"), mustAny("dup-bad", "invalid")}, nil},
				// 5. Two differing unsupported RE2 policies sharing the same ID -> NACKed on conflict.
				{"rev-5", "n-5", []*anypb.Any{mustAny("dup-unsup", "unsupported"), mustAny("dup-unsup", "unsupported-alt")}, nil},
				// 6. Two identical unsupported RE2 policies sharing the same ID -> ACKed.
				{"rev-6", "n-6", []*anypb.Any{mustAny("valid-policy", ""), mustAny("dup-same", "unsupported"), mustAny("dup-same", "unsupported")}, nil},
				// 7. Unsupported-only revision -> ACKed (does not stall rollout).
				{"rev-7", "n-7", []*anypb.Any{mustAny("unsupported-re2", "unsupported")}, nil},
			}
			for _, st := range steps {
				if err := stream.Send(&discoveryv3.DiscoveryResponse{
					VersionInfo: st.version,
					Nonce:       st.nonce,
					TypeUrl:     xdsPolicyTypeURL,
					Resources:   []*anypb.Any{collectorResource(t, st.version, st.policies...)},
				}); err != nil {
					return err
				}
				req, err := srv.recv(stream)
				if err != nil {
					return err
				}
				responses <- req
				if st.waitCh != nil {
					select {
					case <-st.waitCh:
					case <-stream.Context().Done():
						return stream.Context().Err()
					}
				}
			}
			<-stream.Context().Done()
			return stream.Context().Err()
		},
	}

	core, logs := observer.New(zapcore.InfoLevel)
	m := newTestManager(t, startFakeADSServer(t, srv))
	m.logger = zap.New(core)
	m.initialSyncTimeout = 5 * time.Second
	require.NoError(t, m.Start())
	t.Cleanup(func() { require.NoError(t, m.Stop()) })

	nextResp := func() *discoveryv3.DiscoveryRequest {
		t.Helper()
		select {
		case r := <-responses:
			return r
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for DiscoveryRequest")
			return nil
		}
	}

	r1 := nextResp()
	assert.Nil(t, r1.GetErrorDetail(), "rev-1 with unsupported RE2 must be ACKed")
	assert.Equal(t, "rev-1", r1.GetVersionInfo())
	assert.Equal(t, "n-1", r1.GetResponseNonce())

	require.Eventually(t, func() bool {
		ps := ActivePolicySet()
		return ps != nil && ps.RevisionID == "rev-1"
	}, 2*time.Second, 10*time.Millisecond)
	ps1 := ActivePolicySet()
	assert.Contains(t, ps1.Policies, "valid-policy")
	assert.NotContains(t, ps1.Policies, "unsupported-re2")
	require.Len(t, ps1.FailedPolicies, 1)
	assert.Equal(t, "unsupported-re2", ps1.FailedPolicies[0].ID)
	assert.ErrorIs(t, ps1.FailedPolicies[0].Err, ErrPolicyUnsupportedRegex)
	close(rev1Checked)

	r2 := nextResp()
	require.NotNil(t, r2.GetErrorDetail(), "rev-2 mixing unsupported RE2 and invalid policy must be NACKed")
	assert.Equal(t, "rev-1", r2.GetVersionInfo())
	assert.Equal(t, "n-2", r2.GetResponseNonce())

	r3 := nextResp()
	require.NotNil(t, r3.GetErrorDetail(), "rev-3 with unsupported RE2 colliding with a valid policy ID must be NACKed")
	assert.Equal(t, "rev-1", r3.GetVersionInfo())
	assert.Equal(t, "n-3", r3.GetResponseNonce())

	r4 := nextResp()
	require.NotNil(t, r4.GetErrorDetail(), "rev-4 with unsupported RE2 colliding with an invalid policy ID must be NACKed")
	assert.Equal(t, "rev-1", r4.GetVersionInfo())
	assert.Equal(t, "n-4", r4.GetResponseNonce())

	r5 := nextResp()
	require.NotNil(t, r5.GetErrorDetail(), "rev-5 with differing unsupported RE2 policies sharing an ID must be NACKed")
	assert.Contains(t, r5.GetErrorDetail().GetMessage(), ErrDuplicatePolicyID.Error())
	assert.Equal(t, "rev-1", r5.GetVersionInfo())
	assert.Equal(t, "n-5", r5.GetResponseNonce())

	r6 := nextResp()
	assert.Nil(t, r6.GetErrorDetail(), "rev-6 with identical unsupported RE2 duplicate policies must be ACKed")
	assert.Equal(t, "rev-6", r6.GetVersionInfo())
	assert.Equal(t, "n-6", r6.GetResponseNonce())

	r7 := nextResp()
	assert.Nil(t, r7.GetErrorDetail(), "rev-7 containing only unsupported RE2 must be ACKed")
	assert.Equal(t, "rev-7", r7.GetVersionInfo())
	assert.Equal(t, "n-7", r7.GetResponseNonce())

	require.Eventually(t, func() bool {
		ps := ActivePolicySet()
		if ps == nil || ps.RevisionID != "rev-7" || len(ps.Policies) != 0 || len(ps.FailedPolicies) != 1 {
			return false
		}
		applied := logs.FilterMessage("Applied xDS policy set").All()
		return len(applied) > 0 && applied[len(applied)-1].ContextMap()["version"] == "rev-7"
	}, 2*time.Second, 10*time.Millisecond)

	ps7 := ActivePolicySet()
	assert.Equal(t, "unsupported-re2", ps7.FailedPolicies[0].ID)
	assert.ErrorIs(t, ps7.FailedPolicies[0].Err, ErrPolicyUnsupportedRegex)
	assert.NotEmpty(t, logs.FilterMessage("xDS revision contains policies with unsupported RE2 regex syntax; failing open for affected policies").All())
	assert.NotEmpty(t, logs.FilterMessage("All policies in xDS revision were skipped due to unsupported RE2 regex syntax, clearing the active policy set").All())
	applied := logs.FilterMessage("Applied xDS policy set").All()
	require.NotEmpty(t, applied)
	assert.Equal(t, int64(1), applied[len(applied)-1].ContextMap()["skipped_policies"])
}
