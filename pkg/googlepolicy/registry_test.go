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
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
)

func resetState(t *testing.T) {
	t.Helper()
	policySetMu.Lock()
	defer policySetMu.Unlock()
	activePolicySet = nil
	previousPolicySets = []*PolicySet{}
	watcherChannels = []chan struct{}{}
	activeProviders.Store(0)
	activeProcessors = map[string]int{}
	// Restored here as well as by the tests that shrink it, so a test that
	// forgets cannot quietly change the outcome of everything that runs after.
	maxPreviousPolicySets = defaultMaxPreviousPolicySets
}

func TestActivePolicySet_InitialState(t *testing.T) {
	resetState(t)

	assert.Nil(t, ActivePolicySet())
	assert.Empty(t, PreviousPolicySets())
	assert.False(t, IsControlPlaneActive())
}

func TestRegisterUnregisterProvider(t *testing.T) {
	resetState(t)

	assert.False(t, IsControlPlaneActive())

	RegisterProvider()
	assert.True(t, IsControlPlaneActive())

	UnregisterProvider()
	assert.False(t, IsControlPlaneActive())
}

func TestRegisterUnregisterProcessor(t *testing.T) {
	resetState(t)

	logsPipe := CanonicalPipelineID(SignalLogs)
	metricsPipe := CanonicalPipelineID(SignalMetrics)
	assert.Equal(t, "logs/googlecontrolplane", logsPipe)
	assert.Equal(t, "metrics/googlecontrolplane", metricsPipe)
	assert.Equal(t, "traces/googlecontrolplane", CanonicalPipelineID(SignalTraces))

	// Empty pipeline IDs are ignored.
	RegisterProcessor("")
	assert.False(t, HasActiveProcessor(""))
	UnregisterProcessor("")

	assert.False(t, HasActiveProcessor(logsPipe))

	// Multiple instances on the same pipeline are reference-counted.
	RegisterProcessor(logsPipe)
	RegisterProcessor(logsPipe)
	assert.True(t, HasActiveProcessor(logsPipe))
	assert.False(t, HasActiveProcessor(metricsPipe))

	UnregisterProcessor(logsPipe)
	assert.True(t, HasActiveProcessor(logsPipe))

	UnregisterProcessor(logsPipe)
	assert.False(t, HasActiveProcessor(logsPipe))

	// Extra unregister calls do not underflow below zero.
	UnregisterProcessor(logsPipe)
	RegisterProcessor(logsPipe)
	assert.True(t, HasActiveProcessor(logsPipe))
}

func TestSetActivePolicySet_NilHandling(t *testing.T) {
	resetState(t)

	SetActivePolicySet(nil)
	assert.Nil(t, ActivePolicySet())
	assert.Empty(t, PreviousPolicySets())
}

func TestSetActivePolicySet_TransitionsAndRollback(t *testing.T) {
	resetState(t)

	ps1 := &PolicySet{RevisionID: "rev-1", ReceivedAt: time.Now()}
	ps2 := &PolicySet{RevisionID: "rev-2", ReceivedAt: time.Now()}
	ps3 := &PolicySet{RevisionID: "rev-3", ReceivedAt: time.Now()}

	// 1. Set ps1
	SetActivePolicySet(ps1)
	assert.Equal(t, ps1, ActivePolicySet())
	assert.Empty(t, PreviousPolicySets())

	// 2. Duplicate revision is ignored
	ps1Dup := &PolicySet{RevisionID: "rev-1", ReceivedAt: time.Now()}
	SetActivePolicySet(ps1Dup)
	assert.Equal(t, ps1, ActivePolicySet())
	assert.Empty(t, PreviousPolicySets())

	// 3. Set ps2 -> ps1 archived
	SetActivePolicySet(ps2)
	assert.Equal(t, ps2, ActivePolicySet())
	prev := PreviousPolicySets()
	require.Len(t, prev, 1)
	assert.Equal(t, ps1, prev[0])

	// 4. Set ps3 -> ps2 archived at index 0, ps1 at index 1
	SetActivePolicySet(ps3)
	assert.Equal(t, ps3, ActivePolicySet())
	prev = PreviousPolicySets()
	require.Len(t, prev, 2)
	assert.Equal(t, ps2, prev[0])
	assert.Equal(t, ps1, prev[1])

	// 5. Rollback to ps2
	RollbackActivePolicySet()
	assert.Equal(t, ps2, ActivePolicySet())
	prev = PreviousPolicySets()
	require.Len(t, prev, 1)
	assert.Equal(t, ps1, prev[0])

	// 6. Rollback to ps1
	RollbackActivePolicySet()
	assert.Equal(t, ps1, ActivePolicySet())
	assert.Empty(t, PreviousPolicySets())

	// 7. Rollback with empty history -> active becomes nil
	RollbackActivePolicySet()
	assert.Nil(t, ActivePolicySet())
	assert.Empty(t, PreviousPolicySets())

	// 8. Rollback again stays nil
	RollbackActivePolicySet()
	assert.Nil(t, ActivePolicySet())
	assert.Empty(t, PreviousPolicySets())
}

func TestSetActivePolicySet_HistoryIsBounded(t *testing.T) {
	resetState(t)

	maxPreviousPolicySets = 3
	defer func() { maxPreviousPolicySets = defaultMaxPreviousPolicySets }()

	// Far more revisions than the cap, as a long-lived collector would see.
	const revisions = 20
	for i := 0; i < revisions; i++ {
		SetActivePolicySet(&PolicySet{
			RevisionID: fmt.Sprintf("rev-%d", i),
			ReceivedAt: time.Now(),
		})
	}

	prev := PreviousPolicySets()
	require.Len(t, prev, maxPreviousPolicySets)

	// The newest are kept and the oldest dropped, not the other way around.
	require.NotNil(t, ActivePolicySet())
	assert.Equal(t, "rev-19", ActivePolicySet().RevisionID)
	assert.Equal(t, "rev-18", prev[0].RevisionID)
	assert.Equal(t, "rev-17", prev[1].RevisionID)
	assert.Equal(t, "rev-16", prev[2].RevisionID)

	// The dropped sets must be unreachable, not just past the end of the
	// slice. A trim written as a plain re-slice would pass every assertion
	// above while leaving all twenty revisions alive in the backing array,
	// which is precisely the leak the bound exists to close.
	policySetMu.RLock()
	defer policySetMu.RUnlock()
	backing := previousPolicySets[:cap(previousPolicySets)]
	for i := len(previousPolicySets); i < len(backing); i++ {
		assert.Nilf(t, backing[i], "backing array slot %d still references a dropped policy set", i)
	}
}

func TestPolicySet_PreviousPolicySets_Isolation(t *testing.T) {
	resetState(t)

	ps1 := &PolicySet{RevisionID: "rev-1", ReceivedAt: time.Now()}
	ps2 := &PolicySet{RevisionID: "rev-2", ReceivedAt: time.Now()}

	SetActivePolicySet(ps1)
	SetActivePolicySet(ps2)

	prev := PreviousPolicySets()
	require.Len(t, prev, 1)

	// Mutating the returned slice must not affect internal state
	prev[0] = nil
	assert.NotNil(t, PreviousPolicySets()[0])
}

func TestActivePolicySet_Isolation(t *testing.T) {
	resetState(t)

	ps := &PolicySet{
		RevisionID: "rev-1",
		ReceivedAt: time.Now(),
		Policies: map[string]*PolicySetEntry{
			"policy-1": {
				Processed: false,
			},
		},
	}
	SetActivePolicySet(ps)

	active := ActivePolicySet()
	require.NotNil(t, active)
	assert.False(t, active.Policies["policy-1"].Processed)

	// Mutating the returned copy must not affect internal state
	active.RevisionID = "mutated-rev"
	active.Policies["policy-1"].Processed = true
	active.Policies["new-policy"] = &PolicySetEntry{}

	fresh := ActivePolicySet()
	assert.Equal(t, "rev-1", fresh.RevisionID)
	assert.False(t, fresh.Policies["policy-1"].Processed)
	assert.NotContains(t, fresh.Policies, "new-policy")
}

func TestPolicySet_ConcurrentAccess_RaceDetector(t *testing.T) {
	resetState(t)

	var wg sync.WaitGroup
	stop := make(chan struct{})

	// Concurrently read ActivePolicySet and PreviousPolicySets
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ch := RegisterWatcherChannel()
			defer UnregisterWatcherChannel(ch)

			for {
				select {
				case <-stop:
					return
				case <-ch:
					_ = ActivePolicySet()
				default:
					_ = ActivePolicySet()
					prev := PreviousPolicySets()
					for _, p := range prev {
						if p != nil {
							_ = p.RevisionID
						}
					}
				}
			}
		}()
	}

	// Concurrently write updates and rollbacks
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				ps := &PolicySet{
					RevisionID: fmt.Sprintf("rev-%d-%d", workerID, j),
					ReceivedAt: time.Now(),
				}
				SetActivePolicySet(ps)
				if j%3 == 0 {
					RollbackActivePolicySet()
				}
			}
		}(i)
	}

	// Allow writers to complete
	time.Sleep(100 * time.Millisecond)
	close(stop)
	wg.Wait()
}

func TestWatcherChannel_ReceivesSignalOnSetActiveAndRollback(t *testing.T) {
	resetState(t)

	watcher := RegisterWatcherChannel()
	defer UnregisterWatcherChannel(watcher)

	// 1. Initial SetActive triggers signal
	ps1 := &PolicySet{RevisionID: "rev-1", ReceivedAt: time.Now()}
	SetActivePolicySet(ps1)

	select {
	case <-watcher:
		assert.Equal(t, ps1, ActivePolicySet())
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for watcher signal on SetActivePolicySet")
	}

	// 2. Duplicate revision does NOT trigger signal
	ps1Dup := &PolicySet{RevisionID: "rev-1", ReceivedAt: time.Now()}
	SetActivePolicySet(ps1Dup)

	select {
	case <-watcher:
		t.Fatal("unexpected watcher signal on duplicate revision")
	default:
		// Expected: no signal
	}

	// 3. Rollback triggers signal
	ps2 := &PolicySet{RevisionID: "rev-2", ReceivedAt: time.Now()}
	SetActivePolicySet(ps2)
	<-watcher // drain signal from ps2

	RollbackActivePolicySet()
	select {
	case <-watcher:
		assert.Equal(t, ps1, ActivePolicySet())
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for watcher signal on RollbackActivePolicySet")
	}

	// 4. Rollback to nil triggers signal
	RollbackActivePolicySet()
	select {
	case <-watcher:
		assert.Nil(t, ActivePolicySet())
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for watcher signal on rollback to nil")
	}

	// 5. Rollback when already nil does NOT trigger signal
	RollbackActivePolicySet()
	select {
	case <-watcher:
		t.Fatal("unexpected watcher signal on no-op rollback")
	default:
		// Expected: no signal
	}
}

func TestWatcherChannel_Unregister(t *testing.T) {
	resetState(t)

	watcher := RegisterWatcherChannel()
	UnregisterWatcherChannel(watcher)

	ps := &PolicySet{RevisionID: "rev-1", ReceivedAt: time.Now()}
	SetActivePolicySet(ps)

	select {
	case <-watcher:
		t.Fatal("unregistered watcher received a signal")
	default:
		// Expected: no signal
	}
}

func TestWatcherChannel_NonBlockingWhenFull(t *testing.T) {
	resetState(t)

	watcher := RegisterWatcherChannel()
	defer UnregisterWatcherChannel(watcher)

	// Send multiple updates without consuming from the channel
	for i := 0; i < 5; i++ {
		SetActivePolicySet(&PolicySet{
			RevisionID: fmt.Sprintf("rev-%d", i),
			ReceivedAt: time.Now(),
		})
	}

	// Channel buffer of 1 holds exactly one signal; subsequent calls do not block
	select {
	case <-watcher:
		// Expected: signal received
	default:
		t.Fatal("expected pending signal on watcher channel")
	}
}

// TestStripTypeKey pins the envelope-stripping contract. "type" selects the
// driver and has no counterpart in any policy proto, so the registry must
// remove it before handing the map to a driver -- and must not mutate the
// caller's map while doing so.
func TestStripTypeKey(t *testing.T) {
	raw := map[string]any{
		"type":   "log_filter",
		"id":     "keep-other-keys",
		"action": "ACTION_DROP",
	}

	stripped := stripTypeKey(raw)

	assert.NotContains(t, stripped, "type")
	assert.Equal(t, "keep-other-keys", stripped["id"])
	assert.Equal(t, "ACTION_DROP", stripped["action"])
	// The caller's map is untouched.
	assert.Contains(t, raw, "type")
}

// TestStripTypeKeyWithoutTypeKey covers the no-op path: a map that never had
// the envelope key still round-trips unchanged.
func TestStripTypeKeyWithoutTypeKey(t *testing.T) {
	raw := map[string]any{"id": "no-envelope"}

	stripped := stripTypeKey(raw)

	assert.Equal(t, raw, stripped)
}

// fakeProtoDriver claims whatever proto it is handed, standing in for a real
// driver without dragging one of the filter packages into this test binary.
type fakeProtoDriver struct {
	msg proto.Message
}

func (d *fakeProtoDriver) LoadPolicy(map[string]any) (Policy, error)     { return nil, nil }
func (d *fakeProtoDriver) PolicyProto() proto.Message                    { return d.msg }
func (d *fakeProtoDriver) LoadPolicyProto(proto.Message) (Policy, error) { return nil, nil }

// unregisterForTest undoes a registration, since the registry is process-global
// and has no removal API of its own.
func unregisterForTest(t *testing.T, policyType string, protoName protoreflect.FullName) {
	t.Helper()
	t.Cleanup(func() {
		delete(policyRegistry, policyType)
		if protoName != "" {
			delete(policyProtoRegistry, protoName)
		}
	})
}

func TestRegisterPolicyDriver_IndexesDeclaredProto(t *testing.T) {
	protoName := (&policyv1.LogFilterPolicy{}).ProtoReflect().Descriptor().FullName()
	unregisterForTest(t, "proto_indexed", protoName)

	require.NoError(t, RegisterPolicyDriver("proto_indexed", &fakeProtoDriver{msg: &policyv1.LogFilterPolicy{}}))

	got, ok := PolicyTypeForProto(protoName)
	require.True(t, ok)
	assert.Equal(t, "proto_indexed", got)
}

// TestRegisterPolicyDriver_DriverWithoutProtoIsNotIndexed covers the built-in
// source and destination policies, which are plain Go structs with no wire
// proto. They must stay loadable by name while remaining unreachable over xDS.
func TestRegisterPolicyDriver_DriverWithoutProtoIsNotIndexed(t *testing.T) {
	unregisterForTest(t, "no_proto", "")

	require.NoError(t, RegisterPolicyDriver("no_proto", &GenericDriver[*mockTransformationPolicy]{}))

	assert.Contains(t, policyRegistry, "no_proto")
	for _, policyType := range policyProtoRegistry {
		assert.NotEqual(t, "no_proto", policyType)
	}
}

// TestRegisterPolicyDriver_RejectsDuplicateProto guards the routing table
// against ambiguity: two drivers claiming one proto would make the destination
// of an incoming policy depend on package initialisation order.
func TestRegisterPolicyDriver_RejectsDuplicateProto(t *testing.T) {
	protoName := (&policyv1.TraceFilterPolicy{}).ProtoReflect().Descriptor().FullName()
	unregisterForTest(t, "first_claim", protoName)
	unregisterForTest(t, "second_claim", "")

	require.NoError(t, RegisterPolicyDriver("first_claim", &fakeProtoDriver{msg: &policyv1.TraceFilterPolicy{}}))

	err := RegisterPolicyDriver("second_claim", &fakeProtoDriver{msg: &policyv1.TraceFilterPolicy{}})
	require.ErrorIs(t, err, ErrPolicyProtoAlreadyRegistered)
	assert.Contains(t, err.Error(), "first_claim")

	// The rejected driver is not left half-registered.
	assert.NotContains(t, policyRegistry, "second_claim")
	got, _ := PolicyTypeForProto(protoName)
	assert.Equal(t, "first_claim", got)
}

func TestRegisterPolicyDriver_RejectsNilProto(t *testing.T) {
	unregisterForTest(t, "nil_proto", "")

	err := RegisterPolicyDriver("nil_proto", &fakeProtoDriver{msg: nil})
	require.ErrorIs(t, err, ErrPolicyProtoInvalid)
	assert.NotContains(t, policyRegistry, "nil_proto")
}
