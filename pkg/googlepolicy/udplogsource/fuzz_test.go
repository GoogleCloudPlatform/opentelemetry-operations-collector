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

package udplogsource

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

func fuzzSeedPolicies() []*policyv1.UdpLogSourcePolicy {
	return []*policyv1.UdpLogSourcePolicy{
		{Id: "udp-loopback", ListenAddress: "127.0.0.1:1514"},
		{Id: "udp-wildcard-v4", ListenAddress: "0.0.0.0:5514"},
		{Id: "udp-loopback-v6", ListenAddress: "[::1]:1514"},
		{Id: "udp-wildcard-v6", ListenAddress: "[::]:5514"},
		{Id: "udp-mapped-v4", ListenAddress: "[::ffff:127.0.0.1]:1514"},
		{Id: "udp-v6-expanded", ListenAddress: "[0000:0000:0000:0000:0000:0000:0000:0001]:1514"},
		{Id: "udp-invalid-host", ListenAddress: "localhost:1514"},
		{Id: "udp-invalid-zone", ListenAddress: "[fe80::1%eth0]:1514"},
		{Id: "udp-invalid-leading-zero", ListenAddress: "010.0.0.1:0514"},
		{Id: "udp-invalid-dollar", ListenAddress: "127.0.0.1:${PORT}"},
	}
}

func verifyCompiledPolicy(t *testing.T, pol googlepolicy.Policy) {
	t.Helper()
	if pol == nil {
		t.Fatal("compiled policy is nil")
	}
	if strings.TrimSpace(pol.PolicyName()) == "" {
		t.Fatal("compiled policy has empty/whitespace PolicyName")
	}
	if pol.PolicyType() != PolicyType {
		t.Fatalf("expected PolicyType %q, got %q", PolicyType, pol.PolicyType())
	}
	if pol.PolicyClass() != googlepolicy.PolicyClassSource {
		t.Fatalf("expected PolicyClassSource, got %v", pol.PolicyClass())
	}
	if err := pol.Validate(); err != nil {
		t.Fatalf("compiled policy failed Validate(): %v", err)
	}

	srcPol, ok := pol.(googlepolicy.SourcePolicy)
	if !ok {
		t.Fatalf("compiled policy does not implement SourcePolicy: %T", pol)
	}
	recIDs := srcPol.LogReceiverIDs()
	if len(recIDs) == 0 {
		t.Fatal("expected at least 1 log receiver ID")
	}
	for i, id := range recIDs {
		if id.Type().String() != ReceiverType {
			t.Fatalf("expected receiver type %q, got %q", ReceiverType, id.Type().String())
		}
		if id.Name() == "" {
			t.Fatal("receiver ID name cannot be empty")
		}
		if strings.ContainsAny(id.Name(), "/\\ :[]$%\t\r\n") {
			t.Fatalf("receiver ID name %q contains forbidden character", id.Name())
		}
		var parsed component.ID
		if err := parsed.UnmarshalText([]byte(id.String())); err != nil {
			t.Fatalf("receiver ID %q failed component.ID unmarshaling: %v", id.String(), err)
		}
		if i > 0 && strings.Compare(recIDs[i-1].Name(), id.Name()) >= 0 {
			t.Fatalf("receiver IDs not strictly sorted: %q before %q", recIDs[i-1].Name(), id.Name())
		}
	}
	if srcPol.MetricReceiverIDs() != nil {
		t.Fatal("MetricReceiverIDs must be nil")
	}
	if srcPol.TraceReceiverIDs() != nil {
		t.Fatal("TraceReceiverIDs must be nil")
	}

	conf, err := srcPol.Evaluate(context.Background())
	if err != nil {
		t.Fatalf("Evaluate() failed: %v", err)
	}
	if conf == nil {
		t.Fatal("Evaluate() returned nil conf")
	}
	receivers, ok := conf.ToStringMap()["receivers"].(map[string]any)
	if !ok || len(receivers) != len(recIDs) {
		t.Fatalf("expected %d receivers in confmap, got %v", len(recIDs), conf.ToStringMap()["receivers"])
	}
	for _, id := range recIDs {
		rCfg, ok := receivers[id.String()].(map[string]any)
		if !ok {
			t.Fatalf("receiver %q missing from evaluated confmap", id.String())
		}
		if rCfg["one_log_per_packet"] != true {
			t.Fatalf("receiver %q missing one_log_per_packet=true", id.String())
		}
		if rCfg["add_attributes"] != true {
			t.Fatalf("receiver %q missing add_attributes=true", id.String())
		}
		if rCfg["resolve_names"] != false {
			t.Fatalf("receiver %q missing resolve_names=false", id.String())
		}
	}
}

func FuzzSanitizeListenAddress(f *testing.F) {
	seeds := []string{
		"127.0.0.1:1514",
		"0.0.0.0:5514",
		"[::1]:1514",
		"[::]:5514",
		"[::ffff:127.0.0.1]:1514",
		"[2001:DB8::1]:1514",
		":514",
		"localhost:1514",
		"::1:1514",
		"[fe80::1%eth0]:1514",
		"010.0.0.1:1514",
		"127.0.0.1:0514",
		"127.0.0.1:0",
		"127.0.0.1:65536",
		"127.0.0.1:${PORT}",
		"127.0.0.1:1514\x00",
		" 127.0.0.1:1514",
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, raw string) {
		san, err := SanitizeListenAddress(raw)
		if err != nil {
			return
		}
		if san == "" {
			t.Fatalf("SanitizeListenAddress(%q) returned empty name with nil error", raw)
		}
		if san != strings.ToLower(san) {
			t.Fatalf("SanitizeListenAddress(%q) = %q is not lowercase", raw, san)
		}
		if strings.ContainsAny(san, "/\\ :[]$%\t\r\n.") {
			t.Fatalf("SanitizeListenAddress(%q) = %q contains forbidden character", raw, san)
		}
		var parsed component.ID
		if err := parsed.UnmarshalText([]byte(ReceiverType + "/" + san)); err != nil {
			t.Fatalf("SanitizeListenAddress(%q) = %q fails component.ID unmarshaling: %v", raw, san, err)
		}
	})
}

func FuzzPolicy_ProtoAndJSON(f *testing.F) {
	f.Add([]byte{})
	for _, seed := range fuzzSeedPolicies() {
		wireBytes, err := proto.Marshal(seed)
		if err != nil {
			f.Fatalf("proto.Marshal seed %q: %v", seed.GetId(), err)
		}
		f.Add(wireBytes)

		jsonBytes, err := protojson.Marshal(seed)
		if err != nil {
			f.Fatalf("protojson.Marshal seed %q: %v", seed.GetId(), err)
		}
		f.Add(jsonBytes)
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		pb := &policyv1.UdpLogSourcePolicy{}
		if err := proto.Unmarshal(data, pb); err == nil {
			ps, err := googlepolicy.MakePolicySetFromProtos("projects/p/locations/l/policySets/ps", "fuzz-rev", []proto.Message{pb})
			if err == nil {
				if len(ps.Policies) != 1 {
					t.Fatalf("expected 1 compiled policy, got %d", len(ps.Policies))
				}
				for _, entry := range ps.Policies {
					verifyCompiledPolicy(t, entry.PolicyObj)

					if rtBytes, err := protojson.Marshal(pb); err == nil {
						var rtMap map[string]any
						if err := json.Unmarshal(rtBytes, &rtMap); err == nil && rtMap != nil {
							rtMap["type"] = PolicyType
							rtPS, err := googlepolicy.MakePolicySet("fuzz-rev", []map[string]any{rtMap})
							rtEntry, ok := rtPS.Policies[entry.PolicyObj.PolicyName()]
							if err != nil || len(rtPS.Policies) != 1 || !ok {
								t.Fatalf("protojson round-trip failed MakePolicySet: err=%v, len=%d, ok=%v", err, len(rtPS.Policies), ok)
							}
							verifyCompiledPolicy(t, rtEntry.PolicyObj)
							pRecIDs := entry.PolicyObj.(googlepolicy.SourcePolicy).LogReceiverIDs()
							jRecIDs := rtEntry.PolicyObj.(googlepolicy.SourcePolicy).LogReceiverIDs()
							if len(pRecIDs) != len(jRecIDs) {
								t.Fatalf("receiver ID count mismatch between proto (%d) and JSON (%d)", len(pRecIDs), len(jRecIDs))
							}
							for i := range pRecIDs {
								if pRecIDs[i] != jRecIDs[i] {
									t.Fatalf("receiver ID[%d] mismatch: proto=%v json=%v", i, pRecIDs[i], jRecIDs[i])
								}
							}
						}
					}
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
					verifyCompiledPolicy(t, entry.PolicyObj)
				}
			}
		}
	})
}

func FuzzPolicy_Consolidate(f *testing.F) {
	f.Add("127.0.0.1:1514", "[::ffff:127.0.0.1]:1514")
	f.Add("127.0.0.1:1514", "0.0.0.0:1514")
	f.Add("0.0.0.0:1514", "[::1]:1514")
	f.Add("0.0.0.0:1514", "[::]:1514")
	f.Add("[::1]:1514", "[::]:1514")
	f.Add("127.0.0.1:1514", "127.0.0.1:5514")

	f.Fuzz(func(t *testing.T, addr1, addr2 string) {
		p1, err1 := NewPolicyFromProto(&policyv1.UdpLogSourcePolicy{Id: "p1", ListenAddress: addr1})
		p2, err2 := NewPolicyFromProto(&policyv1.UdpLogSourcePolicy{Id: "p2", ListenAddress: addr2})
		if err1 != nil || err2 != nil {
			return
		}

		m12, err := p1.Consolidate([]googlepolicy.SourcePolicy{p1, p2})
		if err != nil {
			t.Fatalf("Consolidate(p1, p2) failed: %v", err)
		}
		m21, err := p2.Consolidate([]googlepolicy.SourcePolicy{p2, p1})
		if err != nil {
			t.Fatalf("Consolidate(p2, p1) failed: %v", err)
		}

		verifyCompiledPolicy(t, m12)
		verifyCompiledPolicy(t, m21)

		ids12 := m12.LogReceiverIDs()
		ids21 := m21.LogReceiverIDs()
		if len(ids12) != len(ids21) {
			t.Fatalf("Consolidate not commutative: len(%v) != len(%v)", ids12, ids21)
		}
		for i := range ids12 {
			if ids12[i] != ids21[i] {
				t.Fatalf("Consolidate not commutative: %v != %v", ids12, ids21)
			}
		}
	})
}
