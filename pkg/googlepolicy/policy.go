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
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// policySetNamePattern matches a fully qualified PolicySet resource name:
//
//	projects/{p}/locations/{l}/policySets/{ps}
//
// Anything that does not match is assumed not to have come from the control
// plane (for example the plain names used by file-sourced policies) and is
// ignored when deriving policy set identity.
var policySetNamePattern = regexp.MustCompile(`^projects/[^/]+/locations/[^/]+/policySets/[^/]+$`)

// policiesSegment separates the PolicySet resource name from the policy ID
// within a control plane policy resource name:
//
//	projects/{p}/locations/{l}/policySets/{ps}/policies/{policy}
const policiesSegment = "/policies/"

// revisionsSegment separates the PolicySet resource name from the revision ID
// within a control plane PolicySet revision resource name:
//
//	projects/{p}/locations/{l}/policySets/{ps}/revisions/{revision}
const revisionsSegment = "/revisions/"

var (
	ErrPolicyNotFound           = errors.New("policy not found")
	ErrPolicyTypeFieldMissing   = errors.New("critical policy field 'type' was not found")
	ErrPolicyTypeFieldWrongType = errors.New("critical policy field 'type' is not a string")
	ErrDuplicatePolicyID        = errors.New("conflicting duplicate policy id")
)

// PolicyClass is the class of a policy. https://xkcd.com/703/
type PolicyClass string

const (
	PolicyClassDestination    PolicyClass = "destination"
	PolicyClassSource         PolicyClass = "source"
	PolicyClassTransformation PolicyClass = "transformation"
)

// Policy is an interface that all policies of all classes implement.
type Policy interface {
	PolicyName() string
	PolicyType() string
	PolicyClass() PolicyClass
	Validate() error
}

// FilterResult represents the outcome of evaluating a telemetry item against a policy.
type FilterResult uint8

const (
	// FilterNoMatch indicates the policy conditions did not match the item.
	FilterNoMatch FilterResult = iota
	// FilterKeep indicates the policy matched and explicitly keeps the item (ACTION_KEEP).
	FilterKeep
	// FilterDrop indicates the policy matched and drops the item (ACTION_DROP).
	FilterDrop
)

// LogContext holds the contextual information needed to evaluate a single log record.
type LogContext struct {
	Record            plog.LogRecord
	Resource          pcommon.Resource
	Scope             pcommon.InstrumentationScope
	ResourceSchemaURL string
	ScopeSchemaURL    string
}

// LogFilterPolicyEvaluator is implemented by transformation policies that evaluate
// log filter rules (e.g., LogFilterPolicy in pkg/googlepolicy/logfilter).
type LogFilterPolicyEvaluator interface {
	TransformationPolicy
	FilterLog(ctx LogContext) FilterResult
}

// TransformResult represents the outcome of evaluating and applying a
// transform policy against a telemetry item.
type TransformResult uint8

const (
	// TransformNoMatch indicates the policy conditions did not match the item
	// (or the operation yielded no modification).
	TransformNoMatch TransformResult = iota
	// TransformModified indicates the policy matched and modified the item in-place.
	TransformModified
)

// TransformStage represents the concrete operation stage of a transform policy.
// Active transform policies execute in ascending stage order:
// TransformStageRename -> TransformStageAdd -> TransformStageRemove -> TransformStageRedact,
// with lexicographical PolicyName() tie-breaking within each stage.
type TransformStage uint8

const (
	// TransformStageUnspecified indicates an uninitialized or unknown transform stage.
	TransformStageUnspecified TransformStage = iota
	// TransformStageRename executes first to standardize legacy attribute keys.
	TransformStageRename
	// TransformStageAdd executes second to inject tags or fallback defaults.
	TransformStageAdd
	// TransformStageRemove executes third to delete unneeded attributes before regex scrubbing.
	TransformStageRemove
	// TransformStageRedact executes fourth to mask sensitive substrings across surviving fields.
	TransformStageRedact
)

// LogTransformPolicyEvaluator is implemented by transformation policies that
// modify surviving log records in-place (e.g., LogTransformPolicy in
// pkg/googlepolicy/logtransform).
//
// Across a PolicySet, MatchesLog is evaluated once per policy against the
// pre-transform log record before any stage mutates it, and TransformLogStage
// is then invoked across matching policies in global stage order
// (TransformStageRename -> TransformStageAdd -> TransformStageRemove ->
// TransformStageRedact) with ascending PolicyName() tie-breaking.
type LogTransformPolicyEvaluator interface {
	TransformationPolicy
	MatchesLog(ctx LogContext) bool
	TransformLogStage(stage TransformStage, ctx LogContext) TransformResult
	TransformLog(ctx LogContext) TransformResult
}

// MetricContext holds the contextual information needed to evaluate a single
// metric datapoint. DatapointAttributes is empty when the policy set is
// evaluated at instrument level only.
type MetricContext struct {
	Metric                 pmetric.Metric
	DatapointAttributes    pcommon.Map
	AggregationTemporality pmetric.AggregationTemporality
	Resource               pcommon.Resource
	Scope                  pcommon.InstrumentationScope
	ResourceSchemaURL      string
	ScopeSchemaURL         string
}

// MetricFilterPolicyEvaluator is implemented by transformation policies that evaluate
// metric filter rules (e.g., MetricFilterPolicy in pkg/googlepolicy/metricfilter).
type MetricFilterPolicyEvaluator interface {
	TransformationPolicy
	FilterMetric(ctx MetricContext) FilterResult
	// IsDatapointLevel reports whether any matcher inspects datapoint
	// attributes. Policies that do not can be evaluated once per instrument
	// instead of once per datapoint.
	IsDatapointLevel() bool
}

// TraceContext holds the contextual information needed to evaluate a single span.
type TraceContext struct {
	Span              ptrace.Span
	Resource          pcommon.Resource
	Scope             pcommon.InstrumentationScope
	ResourceSchemaURL string
	ScopeSchemaURL    string
}

// TraceFilterPolicyEvaluator is implemented by transformation policies that evaluate
// span filter rules (e.g., TraceFilterPolicy in pkg/googlepolicy/tracefilter).
type TraceFilterPolicyEvaluator interface {
	TransformationPolicy
	FilterTrace(ctx TraceContext) FilterResult
}

// TraceTransformPolicyEvaluator is implemented by transformation policies that
// modify surviving spans in-place (e.g., TraceTransformPolicy in
// pkg/googlepolicy/tracetransform).
//
// Across a PolicySet, MatchesTrace is evaluated once per policy against the
// pre-transform span before any stage mutates it, and TransformTraceStage is
// then invoked across matching policies in global stage order
// (TransformStageRename -> TransformStageAdd -> TransformStageRemove ->
// TransformStageRedact) with ascending PolicyName() tie-breaking.
type TraceTransformPolicyEvaluator interface {
	TransformationPolicy
	MatchesTrace(ctx TraceContext) bool
	TransformTraceStage(stage TransformStage, ctx TraceContext) TransformResult
	TransformTrace(ctx TraceContext) TransformResult
}

// TraceSamplingPolicyEvaluator is implemented by transformation policies that
// evaluate trace sampling rules (e.g., TraceSamplingPolicy in
// pkg/googlepolicy/tracesampling).
type TraceSamplingPolicyEvaluator interface {
	TransformationPolicy
	MatchesTrace(ctx TraceContext) bool
	Threshold() uint64
	SamplingPercent() float64
}

// ComponentPolicy is an extended interface that any policy that produces config
// will implement (currently Destination and Source policies).
type ComponentPolicy interface {
	Policy
	Evaluate(ctx context.Context) (*confmap.Conf, error)
}

// SourcePolicy is an extended interface that any Source policy will implement.
// Workload source policies contribute receivers that are merged into canonical
// shared pipelines (logs/googlecontrolplane, metrics/googlecontrolplane,
// traces/googlecontrolplane).
type SourcePolicy interface {
	ComponentPolicy
	// LogReceiverIDs returns the component IDs of log receivers synthesized by this policy.
	LogReceiverIDs() []component.ID
	// MetricReceiverIDs returns the component IDs of metric receivers synthesized by this policy.
	MetricReceiverIDs() []component.ID
	// TraceReceiverIDs returns the component IDs of trace receivers synthesized by this policy.
	TraceReceiverIDs() []component.ID
}

// DedicatedPipelineSourcePolicy is an optional interface implemented by source policies
// that require their own dedicated pipelines rather than merging into the shared
// canonical pipelines (e.g. SelfMetricsPolicy).
type DedicatedPipelineSourcePolicy interface {
	SourcePolicy
	LogsPipelines(preExportProcessors []component.ID, exporters []component.ID, extensions []component.ID) (*confmap.Conf, error)
	MetricsPipelines(preExportProcessors []component.ID, exporters []component.ID, extensions []component.ID) (*confmap.Conf, error)
	TracesPipelines(preExportProcessors []component.ID, exporters []component.ID, extensions []component.ID) (*confmap.Conf, error)
}

// ConsolidatableSourcePolicy is an optional interface implemented by SourcePolicy types
// where multiple policies of the same type merge into a single shared receiver instance
// (e.g. multiple FileLogSourcePolicy instances merging their include paths via set union).
type ConsolidatableSourcePolicy interface {
	SourcePolicy
	Consolidate(policies []SourcePolicy) (SourcePolicy, error)
}

// StorageExtensionID is the component ID for the persistent file storage extension.
var StorageExtensionID = component.MustNewIDWithName("file_storage", "googlecontrolplane")

// ContextKeyProjectID is the context key carrying the collector's resolved
// alphanumeric GCP project ID during policy evaluation.
const ContextKeyProjectID = "PROJECT_ID"

// DestinationPolicy is an extended interface that any Destination policy
// will implement.
type DestinationPolicy interface {
	ComponentPolicy
	ExporterIDs() []component.ID
	PreProcessMetricIDs() []component.ID
	PreProcessLogIDs() []component.ID
	PreProcessTraceIDs() []component.ID
	ExtensionIDs() []component.ID
}

// Signal represents an OpenTelemetry telemetry signal type.
type Signal string

const (
	SignalLogs    Signal = "logs"
	SignalMetrics Signal = "metrics"
	SignalTraces  Signal = "traces"
)

// TransformationPolicy is an extended interface that any Transformation policy
// will implement. It represents policies that transform, filter, or sample
// telemetry data in the collector pipelines.
type TransformationPolicy interface {
	Policy
	TargetSignals() []Signal
}

// PolicyDriver is the interface that is used to load a policy
// object of a known policy type.
type PolicyDriver interface {
	LoadPolicy(raw map[string]any) (Policy, error)
}

// ProtoPolicyDriver is an optional extension of PolicyDriver for policies that
// have a wire proto. Implementing it registers the proto's message name as a
// route to the driver's policy type.
//
// This is what lets a policy delivered over xDS reach a driver at all. Such a
// policy arrives as a bare google.protobuf.Any whose body carries no "type"
// field -- LogFilterPolicy and friends have no such field -- so the message
// identity in the type URL is the only routing information available. Every
// other delivery path has the policy type written out by whoever authored the
// config, which is the assumption MakePolicySet documents.
//
// Drivers whose policy has no proto representation, such as the built-in
// source and destination policies that are plain Go structs, simply do not
// implement this and remain unreachable over xDS.
type ProtoPolicyDriver interface {
	PolicyDriver

	// PolicyProto returns an empty instance of the policy's proto message.
	// Only its descriptor is read; the value is never populated or retained.
	PolicyProto() proto.Message

	// LoadPolicyProto builds a Policy from an already-decoded policy proto.
	// The message is the one PolicyProto declares; a driver handed anything
	// else must reject it rather than guess.
	//
	// This is required rather than optional so that a driver which declares a
	// proto cannot silently fall back to the map path: that fallback would be
	// invisible, and it is the path this method exists to avoid.
	LoadPolicyProto(msg proto.Message) (Policy, error)
}

// FailedPolicy represents a policy configuration that failed to load or validate.
type FailedPolicy struct {
	ID    string
	Class PolicyClass
	Err   error
}

// PolicySet is the translation of a set of policies received from a given source
// into internal representations that the Collector can use to evaluate.
type PolicySet struct {
	Policies           map[string]*PolicySetEntry
	FailedPolicies     []FailedPolicy
	PolicySetID        string
	RevisionID         string
	RevisionCreateTime time.Time
	ReceivedAt         time.Time
}

// PolicySetEntry contains the given policy object and a mark for whether it has
// been applied or not, and the error that ocurred if it failed evaluation.
type PolicySetEntry struct {
	PolicyObj Policy
	Processed bool
	Error     error
}

type protoPolicy interface {
	Proto() proto.Message
}

// MakePolicySet builds a PolicySet from raw policy configs on a best-effort
// basis: every config that cannot be turned into a valid Policy is skipped and
// recorded, and the successfully loaded ones are still returned. Identical
// duplicate policy IDs are deduplicated as a no-op; conflicting policies that
// share an ID are rejected so neither takes effect.
//
// The returned PolicySet is always non-nil, so a non-nil error does not mean
// there is nothing usable. Callers decide how strict to be by inspecting the
// returned error and ps.FailedPolicies.
func MakePolicySet(revisionID string, rawPolicyConfigs []map[string]any) (*PolicySet, error) {
	ps, err := makePolicySet(
		"",
		revisionID,
		rawPolicyConfigs,
		func(i int, rawPolicyConfig map[string]any) (Policy, PolicyClass, error) {
			// HARD CODED ASSUMPTION: for each entry the map contains a top-level
			// field called `type` that contains the policy type. This will match up
			// with the registered PolicyDriver.
			//
			// This envelope is what authored config uses to say which driver it
			// means. Policies that arrive as a proto carry their identity in the
			// message type instead and go through MakePolicySetFromProtos, which
			// needs none of this.
			policyTypeRaw, ok := rawPolicyConfig["type"]
			if !ok {
				return nil, "", fmt.Errorf("%w for policy at index %d", ErrPolicyTypeFieldMissing, i)
			}
			policyType, ok := policyTypeRaw.(string)
			if !ok {
				return nil, "", fmt.Errorf("%w for policy at index %d", ErrPolicyTypeFieldWrongType, i)
			}
			return loadPolicyWithClass(policyType, rawPolicyConfig)
		},
		func(rawPolicyConfig map[string]any) (string, bool) {
			if id, ok := rawPolicyConfig["id"].(string); ok && id != "" {
				return id, true
			}
			return "", false
		},
		func(prevRaw map[string]any, prevPolicy Policy, newRaw map[string]any, newPolicy Policy) bool {
			if prevRaw["type"] != newRaw["type"] {
				return false
			}
			return policiesEqual(prevPolicy, newPolicy)
		},
	)
	ps.PolicySetID = derivePolicySetID(ps)
	return ps, err
}

// MakePolicySetFromProtos builds a PolicySet from decoded policy protos, with its
// PolicySetID and RevisionID explicitly provided from the control plane's
// PolicySet revision resource name.
//
// Each policy is routed to a driver by its message type, so no "type" field is
// read from -- or needed in -- the policy body. Identical duplicate policy IDs
// are deduplicated as a no-op (via proto.Equal); conflicting policies that
// share an ID are rejected so neither takes effect.
func MakePolicySetFromProtos(policySetID, revisionID string, msgs []proto.Message) (*PolicySet, error) {
	return makePolicySet(
		policySetID,
		revisionID,
		msgs,
		func(i int, msg proto.Message) (Policy, PolicyClass, error) {
			p, class, err := loadPolicyFromProtoWithClass(msg)
			if err != nil {
				// A bare proto has no name of its own to report, so the position in
				// the revision is the only thing that identifies which one failed.
				return nil, class, fmt.Errorf("policy at index %d: %w", i, err)
			}
			return p, class, nil
		},
		func(msg proto.Message) (string, bool) {
			if idGetter, ok := msg.(interface{ GetId() string }); ok {
				if id := idGetter.GetId(); id != "" {
					return id, true
				}
			}
			return "", false
		},
		func(prevMsg proto.Message, prevPolicy Policy, newMsg proto.Message, newPolicy Policy) bool {
			if prevPolicy.PolicyType() != newPolicy.PolicyType() || prevPolicy.PolicyClass() != newPolicy.PolicyClass() {
				return false
			}
			pa, okA := prevPolicy.(protoPolicy)
			pb, okB := newPolicy.(protoPolicy)
			if okA && okB {
				if paMsg, pbMsg := pa.Proto(), pb.Proto(); paMsg != nil && pbMsg != nil {
					return proto.Equal(paMsg, pbMsg)
				}
				return false
			}
			if okA != okB {
				return false
			}
			return proto.Equal(prevMsg, newMsg)
		},
	)
}

func policiesEqual(a, b Policy) bool {
	if a.PolicyType() != b.PolicyType() || a.PolicyClass() != b.PolicyClass() {
		return false
	}
	pa, okA := a.(protoPolicy)
	pb, okB := b.(protoPolicy)
	if okA && okB {
		if paMsg, pbMsg := pa.Proto(), pb.Proto(); paMsg != nil && pbMsg != nil {
			return proto.Equal(paMsg, pbMsg)
		}
		return false
	}
	if okA != okB {
		return false
	}
	return reflect.DeepEqual(a, b)
}

// makePolicySet accumulates whatever load can make sense of, collecting the
// failures rather than stopping at the first one. It is the shared body of
// MakePolicySet and MakePolicySetFromProtos, which differ only in how a single
// input is turned into a Policy.
func makePolicySet[T any](
	policySetID, revisionID string,
	inputs []T,
	load func(int, T) (Policy, PolicyClass, error),
	explicitIDOf func(T) (string, bool),
	equal func(prevIn T, prevPolicy Policy, newIn T, newPolicy Policy) bool,
) (*PolicySet, error) {
	ps := &PolicySet{
		Policies:    make(map[string]*PolicySetEntry, len(inputs)),
		PolicySetID: policySetID,
		RevisionID:  revisionID,
		ReceivedAt:  time.Now(),
	}

	errs := make([]error, 0, len(inputs))
	seenInputs := make(map[string]T, len(inputs))
	conflicted := make(map[string]bool)
	failedIdx := make(map[string]int)

	mergeFailedClass := func(idx int, class PolicyClass) {
		if ps.FailedPolicies[idx].Class != class {
			ps.FailedPolicies[idx].Class = ""
		}
	}

	recordConflict := func(id string, class PolicyClass) {
		if conflicted[id] {
			if idx, ok := failedIdx[id]; ok {
				mergeFailedClass(idx, class)
			}
			return
		}
		conflicted[id] = true
		delete(ps.Policies, id)
		conflictErr := fmt.Errorf("%w: %w: %q", ErrPolicyFailedValidation, ErrDuplicatePolicyID, id)
		errs = append(errs, conflictErr)
		if idx, ok := failedIdx[id]; ok {
			mergeFailedClass(idx, class)
			ps.FailedPolicies[idx].Err = errors.Join(ps.FailedPolicies[idx].Err, conflictErr)
			return
		}
		failedIdx[id] = len(ps.FailedPolicies)
		ps.FailedPolicies = append(ps.FailedPolicies, FailedPolicy{
			ID:    id,
			Class: class,
			Err:   conflictErr,
		})
	}

	for i, in := range inputs {
		p, class, err := load(i, in)
		if err != nil {
			errs = append(errs, err)
			id, hasExplicitID := explicitIDOf(in)
			if !hasExplicitID {
				ps.FailedPolicies = append(ps.FailedPolicies, FailedPolicy{
					ID:    fmt.Sprintf("index_%d", i),
					Class: class,
					Err:   err,
				})
				continue
			}
			if idx, exists := failedIdx[id]; exists {
				mergeFailedClass(idx, class)
				ps.FailedPolicies[idx].Err = errors.Join(ps.FailedPolicies[idx].Err, err)
			} else {
				failedIdx[id] = len(ps.FailedPolicies)
				ps.FailedPolicies = append(ps.FailedPolicies, FailedPolicy{
					ID:    id,
					Class: class,
					Err:   err,
				})
			}
			if existing, exists := ps.Policies[id]; exists {
				recordConflict(id, existing.PolicyObj.PolicyClass())
			}
			continue
		}

		name := p.PolicyName()
		if conflicted[name] {
			if idx, ok := failedIdx[name]; ok {
				mergeFailedClass(idx, class)
			}
			continue
		}
		if _, failed := failedIdx[name]; failed {
			recordConflict(name, class)
			continue
		}
		if existing, exists := ps.Policies[name]; exists {
			if equal(seenInputs[name], existing.PolicyObj, in, p) {
				continue
			}
			conflictClass := class
			if existing.PolicyObj.PolicyClass() != class {
				conflictClass = ""
			}
			recordConflict(name, conflictClass)
			continue
		}

		ps.Policies[name] = &PolicySetEntry{PolicyObj: p}
		seenInputs[name] = in
	}

	return ps, errors.Join(errs...)
}

// derivePolicySetID extracts the PolicySet resource name from the policies in ps.
//
// Control plane policies carry IDs formatted as:
//
//	projects/{p}/locations/{l}/policySets/{ps}/policies/{policyID}
//
// Plain names (such as file-sourced policies) are ignored. If policies in the
// same set claim different policySet resource names, "" is returned.
func derivePolicySetID(ps *PolicySet) string {
	found := ""
	check := func(policyName string) bool {
		id, ok := policySetNameOf(policyName)
		if !ok {
			return true
		}
		if found == "" {
			found = id
			return true
		}
		return found == id
	}
	for _, entry := range ps.Policies {
		if entry == nil || entry.PolicyObj == nil {
			continue
		}
		if !check(entry.PolicyObj.PolicyName()) {
			return ""
		}
	}
	for _, fp := range ps.FailedPolicies {
		if !check(fp.ID) {
			return ""
		}
	}
	return found
}

func policySetNameOf(policyName string) (string, bool) {
	idx := strings.LastIndex(policyName, policiesSegment)
	if idx < 0 {
		return "", false
	}
	suffix := policyName[idx+len(policiesSegment):]
	if suffix == "" || strings.Contains(suffix, "/") {
		return "", false
	}
	prefix := policyName[:idx]
	if !policySetNamePattern.MatchString(prefix) {
		return "", false
	}
	return prefix, true
}

// ParsePolicySetRevision parses a fully-qualified PolicySet revision resource name:
//
//	projects/{project}/locations/{location}/policySets/{policy_set}/revisions/{revision}
//
// returning the policySetID (projects/{project}/locations/{location}/policySets/{policy_set})
// and revisionID ({revision}).
// It returns ok=false if the name does not match this format.
func ParsePolicySetRevision(name string) (policySetID, revisionID string, ok bool) {
	idx := strings.LastIndex(name, revisionsSegment)
	if idx < 0 {
		return "", "", false
	}
	suffix := name[idx+len(revisionsSegment):]
	if suffix == "" || strings.Contains(suffix, "/") {
		return "", "", false
	}
	prefix := name[:idx]
	if !policySetNamePattern.MatchString(prefix) {
		return "", "", false
	}
	return prefix, suffix, true
}

// ClassifyPolicyError returns a canonical OpenTelemetry error.type value
// describing the class of policy load or evaluation error.
func ClassifyPolicyError(err error) string {
	switch {
	case errors.Is(err, ErrPolicyTypeNotFound):
		return "policy_type_not_found"
	case errors.Is(err, ErrPolicyFailedValidation):
		return "policy_failed_validation"
	case errors.Is(err, ErrPolicyFailedToLoad):
		return "policy_failed_to_load"
	default:
		return "policy_evaluation_failed"
	}
}

// LoadPoliciesOfClass does what it says on the box.
func (ps *PolicySet) LoadPoliciesOfClass(class PolicyClass) []Policy {
	foundPolicies := make([]Policy, 0, len(ps.Policies))
	for _, pse := range ps.Policies {
		if pse.PolicyObj.PolicyClass() == class {
			foundPolicies = append(foundPolicies, pse.PolicyObj)
		}
	}
	slices.SortFunc(foundPolicies, func(a, b Policy) int {
		return strings.Compare(a.PolicyName(), b.PolicyName())
	})
	return foundPolicies
}

// TransformationPolicies returns all policies in the set that implement TransformationPolicy.
func (ps *PolicySet) TransformationPolicies() []TransformationPolicy {
	foundPolicies := make([]TransformationPolicy, 0)
	for _, pse := range ps.Policies {
		if pse.PolicyObj.PolicyClass() == PolicyClassTransformation {
			if tp, ok := pse.PolicyObj.(TransformationPolicy); ok {
				foundPolicies = append(foundPolicies, tp)
			}
		}
	}
	slices.SortFunc(foundPolicies, func(a, b TransformationPolicy) int {
		return strings.Compare(a.PolicyName(), b.PolicyName())
	})
	return foundPolicies
}

// MarkPolicySuccessful will mark a policy in the set as processed without error.
func (ps *PolicySet) MarkPolicySuccesful(p Policy) {
	ps.markPolicy(p, nil)
}

// MarkPolicyFailed will mark a policy in the set as processed with the given error.
func (ps *PolicySet) MarkPolicyFailed(p Policy, err error) {
	ps.markPolicy(p, err)
}

func (ps *PolicySet) markPolicy(p Policy, err error) {
	pse, ok := ps.Policies[p.PolicyName()]
	if !ok {
		panic("Attempted to mark a policy as applied when not present in the set. This code state should be impossible.")
	}
	pse.Processed = true
	pse.Error = err
}

// Clone returns a deep copy of the PolicySetEntry, or nil if pse is nil.
func (pse *PolicySetEntry) Clone() *PolicySetEntry {
	if pse == nil {
		return nil
	}
	cp := *pse
	return &cp
}

// Clone returns a deep copy of the PolicySet, or nil if ps is nil.
func (ps *PolicySet) Clone() *PolicySet {
	if ps == nil {
		return nil
	}
	clone := &PolicySet{
		PolicySetID:        ps.PolicySetID,
		RevisionID:         ps.RevisionID,
		RevisionCreateTime: ps.RevisionCreateTime,
		ReceivedAt:         ps.ReceivedAt,
	}
	if ps.Policies != nil {
		clone.Policies = make(map[string]*PolicySetEntry, len(ps.Policies))
		for k, v := range ps.Policies {
			clone.Policies[k] = v.Clone()
		}
	}
	if len(ps.FailedPolicies) > 0 {
		clone.FailedPolicies = slices.Clone(ps.FailedPolicies)
	}
	return clone
}

// GenericDriver is a driver that can be used
// to register policy support when all you need
// is a simple mapstructure unmarshal.
type GenericDriver[P Policy] struct{}

// PolicyClass returns the PolicyClass of policies loaded by this driver.
func (gd GenericDriver[P]) PolicyClass() PolicyClass {
	var zero P
	rv := reflect.ValueOf(&zero).Elem()
	if rv.Kind() == reflect.Pointer && rv.IsNil() {
		rv.Set(reflect.New(rv.Type().Elem()))
	}
	return zero.PolicyClass()
}

// LoadPolicy decodes the raw policy config into P. The "type" routing envelope
// key has already been removed by LoadPolicy in the registry, so strict
// mapstructure decoding succeeds.
func (gd *GenericDriver[P]) LoadPolicy(raw map[string]any) (Policy, error) {
	var p P
	conf := confmap.NewFromStringMap(raw)
	if err := conf.Unmarshal(&p); err != nil {
		return nil, err
	}
	return p, nil
}

// ProtoDriver registers a policy whose canonical form is a proto message,
// serving both delivery paths from one constructor: a policy that arrives as a
// proto is handed straight to New, and an authored config is unmarshalled into
// the same message first.
//
// It is generic over the message rather than written out per policy because
// every such driver was otherwise the same twenty lines, differing only in the
// message type and the constructor to call.
type ProtoDriver[P proto.Message] struct {
	// New compiles a validated proto into the package's Policy. It is a field
	// rather than a method because the constructor is package-specific and
	// cannot be reached from the type parameter alone.
	New func(P) (Policy, error)

	// Class is the PolicyClass of policies loaded by this driver. When empty,
	// PolicyClass defaults to PolicyClassTransformation.
	Class PolicyClass
}

// PolicyClass returns the PolicyClass of policies loaded by this driver,
// defaulting to PolicyClassTransformation when Class is unset.
func (d ProtoDriver[P]) PolicyClass() PolicyClass {
	if d.Class != "" {
		return d.Class
	}
	return PolicyClassTransformation
}

// newP returns a fresh, empty P.
//
// P is a pointer type, so its zero value is a typed nil, and protobuf-go's
// generated ProtoReflect tolerates a nil receiver -- it resolves the descriptor
// from the type, not the value. That makes an instance reachable from the type
// parameter alone, with no zero-value field to store.
func (d ProtoDriver[P]) newP() P {
	var zero P
	return zero.ProtoReflect().New().Interface().(P)
}

// PolicyProto returns an empty instance of P for the registry to route on.
func (d ProtoDriver[P]) PolicyProto() proto.Message { return d.newP() }

// LoadPolicyProto builds the policy directly from the decoded message, which is
// the whole point of the type: no serialization happens on this path.
// Unknown wire fields on the message or any nested sub-message are rejected so
// the entire policy fails open atomically rather than silently ignoring
// unrecognized matchers, oneof branches, or fields from a newer schema.
func (d ProtoDriver[P]) LoadPolicyProto(msg proto.Message) (Policy, error) {
	typed, ok := msg.(P)
	if !ok {
		return nil, fmt.Errorf("%w: expected %T, got %T", ErrPolicyProtoMismatch, d.newP(), msg)
	}
	if err := checkNoUnknownFields(typed.ProtoReflect()); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPolicyFailedValidation, err)
	}
	p, err := d.New(typed)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPolicyFailedValidation, err)
	}
	return p, nil
}

// LoadPolicy decodes an authored config into P and loads it. Unknown fields are
// rejected (DiscardUnknown: false) so that a policy containing unrecognized
// fields, matchers, oneof branches, or enum values fails open atomically rather
// than being partially applied.
func (d ProtoDriver[P]) LoadPolicy(raw map[string]any) (Policy, error) {
	jsonBytes, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal raw policy map to json: %w", err)
	}

	pb := d.newP()
	if err := (protojson.UnmarshalOptions{DiscardUnknown: false}).Unmarshal(jsonBytes, pb); err != nil {
		return nil, fmt.Errorf("failed to unmarshal into %T: %w", pb, err)
	}

	p, err := d.New(pb)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPolicyFailedValidation, err)
	}
	return p, nil
}

// checkNoUnknownFields recursively inspects m and all populated nested messages
// for unrecognized wire fields (m.GetUnknown()), returning an error wrapping
// ErrPolicyUnknownFields if any are present.
func checkNoUnknownFields(m protoreflect.Message) error {
	if m == nil || !m.IsValid() {
		return nil
	}
	if len(m.GetUnknown()) > 0 {
		return fmt.Errorf("%w in %s", ErrPolicyUnknownFields, m.Descriptor().FullName())
	}
	var foundErr error
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.IsList():
			if fd.Kind() == protoreflect.MessageKind || fd.Kind() == protoreflect.GroupKind {
				list := v.List()
				for i := 0; i < list.Len(); i++ {
					if err := checkNoUnknownFields(list.Get(i).Message()); err != nil {
						foundErr = err
						return false
					}
				}
			}
		case fd.IsMap():
			valKind := fd.MapValue().Kind()
			if valKind == protoreflect.MessageKind || valKind == protoreflect.GroupKind {
				v.Map().Range(func(_ protoreflect.MapKey, mv protoreflect.Value) bool {
					if err := checkNoUnknownFields(mv.Message()); err != nil {
						foundErr = err
						return false
					}
					return true
				})
				if foundErr != nil {
					return false
				}
			}
		case fd.Kind() == protoreflect.MessageKind || fd.Kind() == protoreflect.GroupKind:
			if err := checkNoUnknownFields(v.Message()); err != nil {
				foundErr = err
				return false
			}
		}
		return true
	})
	return foundErr
}
