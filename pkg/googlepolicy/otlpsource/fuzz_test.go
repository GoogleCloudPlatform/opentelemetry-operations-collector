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

package otlpsource

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy"
	"go.opentelemetry.io/collector/component"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func verifyCompiledOtlpPolicy(t *testing.T, pol googlepolicy.Policy) {
	t.Helper()

	if pol == nil {
		t.Fatal("compiled policy is nil")
	}
	if strings.TrimSpace(pol.PolicyName()) == "" {
		t.Fatalf("compiled policy has empty or whitespace PolicyName: %q", pol.PolicyName())
	}
	if pol.PolicyType() != PolicyType {
		t.Fatalf("PolicyType mismatch: got %q, want %q", pol.PolicyType(), PolicyType)
	}
	if pol.PolicyClass() != googlepolicy.PolicyClassSource {
		t.Fatalf("PolicyClass mismatch: got %v, want %v", pol.PolicyClass(), googlepolicy.PolicyClassSource)
	}

	op, ok := pol.(*Policy)
	if !ok {
		t.Fatalf("expected *Policy, got %T", pol)
	}

	conf, err := op.Evaluate(context.Background())
	if err != nil {
		t.Fatalf("Evaluate() returned error on valid policy: %v", err)
	}
	if got := conf.Get("receivers::otlp/googlecontrolplane::protocols::grpc::endpoint"); got != DefaultGRPCEndpoint {
		t.Fatalf("grpc endpoint mismatch: got %v, want %q", got, DefaultGRPCEndpoint)
	}
	if got := conf.Get("receivers::otlp/googlecontrolplane::protocols::http::endpoint"); got != DefaultHTTPEndpoint {
		t.Fatalf("http endpoint mismatch: got %v, want %q", got, DefaultHTTPEndpoint)
	}

	wantID := component.MustNewIDWithName(ReceiverType, "googlecontrolplane")
	for name, ids := range map[string][]component.ID{
		"logs":    op.LogReceiverIDs(),
		"metrics": op.MetricReceiverIDs(),
		"traces":  op.TraceReceiverIDs(),
	} {
		if len(ids) != 1 || ids[0] != wantID {
			t.Fatalf("%s receiver IDs mismatch: got %v, want [%s]", name, ids, wantID)
		}
	}
}

func FuzzOtlpSourcePolicy(f *testing.F) {
	f.Add([]byte{})
	for _, id := range []string{"", " ", "otlp-1", "projects/p/locations/l/policySets/ps/policies/otlp-source-0000"} {
		pb := &policyv1.OtlpSourcePolicy{Id: id}
		if wireBytes, err := proto.Marshal(pb); err == nil {
			f.Add(wireBytes)
		}
		if jsonBytes, err := protojson.Marshal(pb); err == nil {
			f.Add(jsonBytes)
		}
	}
	f.Add([]byte(`{"id":"otlp-1","unknown":true}`))

	f.Fuzz(func(t *testing.T, data []byte) {
		pb := &policyv1.OtlpSourcePolicy{}
		if err := proto.Unmarshal(data, pb); err == nil {
			ps, err := googlepolicy.MakePolicySetFromProtos("projects/p/locations/l/policySets/ps", "fuzz-rev", []proto.Message{pb})
			if err == nil {
				if len(ps.Policies) != 1 {
					t.Fatalf("expected 1 compiled policy, got %d", len(ps.Policies))
				}
				if len(pb.ProtoReflect().GetUnknown()) > 0 {
					t.Fatal("accepted proto with unknown fields")
				}
				for _, entry := range ps.Policies {
					verifyCompiledOtlpPolicy(t, entry.PolicyObj)
				}
			}
		}

		var rawMap map[string]any
		if err := json.Unmarshal(data, &rawMap); err == nil && rawMap != nil {
			rawMap["type"] = PolicyType
			ps, err := googlepolicy.MakePolicySet("fuzz-rev", []map[string]any{rawMap})
			if err == nil {
				if len(ps.Policies) != 1 {
					t.Fatalf("expected 1 compiled policy, got %d", len(ps.Policies))
				}
				for _, entry := range ps.Policies {
					verifyCompiledOtlpPolicy(t, entry.PolicyObj)
				}
			}
		}
	})
}

func FuzzOtlpSourcePolicy_Consolidation(f *testing.F) {
	f.Add("p1", "p2")
	f.Add("p2", "p1")
	f.Add("same", "same")
	f.Add("", "p2")
	f.Add(" \t", "p2")

	f.Fuzz(func(t *testing.T, id1, id2 string) {
		p1, err1 := NewPolicyFromProto(&policyv1.OtlpSourcePolicy{Id: id1})
		p2, err2 := NewPolicyFromProto(&policyv1.OtlpSourcePolicy{Id: id2})
		if err1 != nil || err2 != nil {
			return
		}

		c12, err := p1.Consolidate([]googlepolicy.SourcePolicy{p1, p2})
		if err != nil {
			t.Fatalf("Consolidate(p1, p2) failed: %v", err)
		}
		c21, err := p2.Consolidate([]googlepolicy.SourcePolicy{p2, p1})
		if err != nil {
			t.Fatalf("Consolidate(p2, p1) failed: %v", err)
		}
		if c12.PolicyName() != c21.PolicyName() {
			t.Fatalf("consolidation not commutative: %q vs %q", c12.PolicyName(), c21.PolicyName())
		}
		verifyCompiledOtlpPolicy(t, c12)
	})
}
