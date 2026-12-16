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

// Package tracetransform compiles and evaluates TraceTransformPolicy configurations.
// It is the single authoritative implementation for span mutations: the
// collector processor walks surviving spans and delegates every
// transformation here in deterministic stage order (rename -> add -> remove -> redact).
package tracetransform

import (
	"errors"
	"fmt"
	"slices"

	policyv1 "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/gen/go/policy/v1"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/internal/matcher"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// PolicyType is the registered policy type identifier for trace transform policies.
const PolicyType = "trace_transform"

// DefaultRedactionReplacement is the replacement string used when TraceRedaction.mask is unset.
const DefaultRedactionReplacement = "[REDACTED]"

// driver loads a TraceTransformPolicy from either shape it can arrive in: the
// proto a control plane sends, or the map an authored config decodes to.
var driver = googlepolicy.ProtoDriver[*policyv1.TraceTransformPolicy]{
	Class: googlepolicy.PolicyClassTransformation,
	New: func(pb *policyv1.TraceTransformPolicy) (googlepolicy.Policy, error) {
		return NewPolicyFromProto(pb)
	},
}

func init() {
	if err := googlepolicy.RegisterPolicyDriver(PolicyType, driver); err != nil {
		panic(err)
	}
}

var (
	// ErrNilProto is returned when a nil TraceTransformPolicy protobuf is provided.
	ErrNilProto = errors.New("trace transform policy proto cannot be nil")
	// ErrMissingID is returned when the policy ID is empty.
	ErrMissingID = errors.New("trace transform policy id cannot be empty")
	// ErrMissingAction is returned when the policy does not specify at least one transform operation.
	ErrMissingAction = errors.New("trace transform policy must specify at least one operation")
	// ErrUnsupportedAction is returned when the policy specifies an operation variant not yet supported.
	ErrUnsupportedAction = errors.New("trace transform policy operation is not supported in this release")
	// ErrMissingTarget is returned when an operation does not specify a target field selector.
	ErrMissingTarget = errors.New("trace transform operation must specify a target field selector")
	// ErrMissingSource is returned when a rename operation does not specify a source field selector.
	ErrMissingSource = errors.New("trace transform rename operation must specify a source field selector")
	// ErrMissingValue is returned when an addition operation does not specify a valid value.
	ErrMissingValue = matcher.ErrMissingValue
	// ErrImmutableField is returned when an operation targets a read-only span field
	// (such as trace_id, span_id, parent_span_id, or kind).
	ErrImmutableField = errors.New("cannot mutate read-only field")
	// ErrEmptyRedactRegex is returned when TraceRedaction explicitly sets regex to "".
	ErrEmptyRedactRegex = errors.New("redact regex cannot be empty; leave pattern unset for whole-field redaction")
)

type compiledAction func(ctx googlepolicy.TraceContext) bool

// Policy represents a compiled, validated TraceTransformPolicy ready for hot-loop evaluation.
type Policy struct {
	proto      *policyv1.TraceTransformPolicy
	matchers   []matcher.CompiledTraceMatcher
	renamings  []compiledAction
	additions  []compiledAction
	removals   []compiledAction
	redactions []compiledAction
}

var _ googlepolicy.TransformationPolicy = (*Policy)(nil)
var _ googlepolicy.TraceTransformPolicyEvaluator = (*Policy)(nil)

// NewPolicyFromProto validates and compiles a TraceTransformPolicy protobuf into a Policy.
func NewPolicyFromProto(pb *policyv1.TraceTransformPolicy) (*Policy, error) {
	if pb == nil {
		return nil, ErrNilProto
	}
	if pb.GetId() == "" {
		return nil, ErrMissingID
	}
	if len(pb.ProtoReflect().GetUnknown()) > 0 {
		return nil, ErrUnsupportedAction
	}
	if len(pb.GetRenamings()) == 0 &&
		len(pb.GetAdditions()) == 0 &&
		len(pb.GetRemovals()) == 0 &&
		len(pb.GetRedactions()) == 0 {
		return nil, ErrMissingAction
	}

	var renamings []compiledAction
	if len(pb.GetRenamings()) > 0 {
		renamings = make([]compiledAction, 0, len(pb.GetRenamings()))
		for i, op := range pb.GetRenamings() {
			cr, err := compileRename(op)
			if err != nil {
				return nil, fmt.Errorf("renamings[%d]: %w", i, err)
			}
			renamings = append(renamings, cr)
		}
	}

	var additions []compiledAction
	if len(pb.GetAdditions()) > 0 {
		additions = make([]compiledAction, 0, len(pb.GetAdditions()))
		for i, op := range pb.GetAdditions() {
			ca, err := compileAdd(op)
			if err != nil {
				return nil, fmt.Errorf("additions[%d]: %w", i, err)
			}
			additions = append(additions, ca)
		}
	}

	var removals []compiledAction
	if len(pb.GetRemovals()) > 0 {
		removals = make([]compiledAction, 0, len(pb.GetRemovals()))
		for i, op := range pb.GetRemovals() {
			cr, err := compileRemove(op)
			if err != nil {
				return nil, fmt.Errorf("removals[%d]: %w", i, err)
			}
			removals = append(removals, cr)
		}
	}

	var (
		redactions     []compiledAction
		unsupportedErr error
	)
	if len(pb.GetRedactions()) > 0 {
		redactions = make([]compiledAction, 0, len(pb.GetRedactions()))
		for i, op := range pb.GetRedactions() {
			crd, err := compileRedact(op)
			if err != nil {
				if errors.Is(err, googlepolicy.ErrPolicyUnsupportedRegex) {
					if unsupportedErr == nil {
						unsupportedErr = fmt.Errorf("redactions[%d]: %w", i, err)
					}
					continue
				}
				return nil, fmt.Errorf("redactions[%d]: %w", i, err)
			}
			redactions = append(redactions, crd)
		}
	}

	matchers := make([]matcher.CompiledTraceMatcher, 0, len(pb.GetMatchers()))
	for i, m := range pb.GetMatchers() {
		if m != nil && hasUnknownFields(m.ProtoReflect()) {
			return nil, fmt.Errorf("matcher[%d]: %w", i, ErrUnsupportedAction)
		}
		cm, err := matcher.CompileTraceMatcher(m)
		if err != nil {
			return nil, fmt.Errorf("matcher[%d]: %w", i, err)
		}
		matchers = append(matchers, cm)
	}
	if unsupportedErr != nil {
		return nil, unsupportedErr
	}

	return &Policy{
		proto:      pb,
		matchers:   matchers,
		renamings:  renamings,
		additions:  additions,
		removals:   removals,
		redactions: redactions,
	}, nil
}

// PolicyName returns the unique identifier of this policy instance.
func (p *Policy) PolicyName() string {
	return p.proto.GetId()
}

// PolicyType returns the type identifier of this policy ("trace_transform").
func (p *Policy) PolicyType() string {
	return PolicyType
}

// PolicyClass returns PolicyClassTransformation for trace transform policies.
func (p *Policy) PolicyClass() googlepolicy.PolicyClass {
	return googlepolicy.PolicyClassTransformation
}

// TargetSignals returns the telemetry signals targeted by this policy (SignalTraces).
func (p *Policy) TargetSignals() []googlepolicy.Signal {
	return []googlepolicy.Signal{googlepolicy.SignalTraces}
}

// Validate checks whether the compiled policy is valid.
func (p *Policy) Validate() error {
	if p.proto == nil {
		return ErrNilProto
	}
	if len(p.renamings) == 0 && len(p.additions) == 0 && len(p.removals) == 0 && len(p.redactions) == 0 {
		return ErrMissingAction
	}
	return nil
}

// Proto returns the underlying protobuf message for this policy.
func (p *Policy) Proto() proto.Message {
	return p.proto
}

// MatchesTrace reports whether every matcher in the policy matches the given
// TraceContext (or true when matchers is empty).
func (p *Policy) MatchesTrace(ctx googlepolicy.TraceContext) bool {
	for i := range p.matchers {
		if !p.matchers[i].Eval(ctx) {
			return false
		}
	}
	return true
}

// TransformTraceStage executes this policy's compiled operations for the given
// stage in slice order without re-evaluating matchers. It returns
// TransformModified if at least one operation in the stage modified ctx, or
// TransformNoMatch otherwise.
func (p *Policy) TransformTraceStage(stage googlepolicy.TransformStage, ctx googlepolicy.TraceContext) googlepolicy.TransformResult {
	var ops []compiledAction
	switch stage {
	case googlepolicy.TransformStageRename:
		ops = p.renamings
	case googlepolicy.TransformStageAdd:
		ops = p.additions
	case googlepolicy.TransformStageRemove:
		ops = p.removals
	case googlepolicy.TransformStageRedact:
		ops = p.redactions
	default:
		return googlepolicy.TransformNoMatch
	}
	var modified bool
	for _, op := range ops {
		if op(ctx) {
			modified = true
		}
	}
	if !modified {
		return googlepolicy.TransformNoMatch
	}
	return googlepolicy.TransformModified
}

// TransformTrace evaluates MatchesTrace once against the pre-transform TraceContext
// and, if all matchers evaluate to true, executes this policy's configured
// operations in global stage order (Rename -> Add -> Remove -> Redact).
// It returns TransformModified if the policy matched and at least one operation
// modified the span, or TransformNoMatch otherwise.
func (p *Policy) TransformTrace(ctx googlepolicy.TraceContext) googlepolicy.TransformResult {
	if !p.MatchesTrace(ctx) {
		return googlepolicy.TransformNoMatch
	}
	var modified bool
	for _, stage := range [...]googlepolicy.TransformStage{
		googlepolicy.TransformStageRename,
		googlepolicy.TransformStageAdd,
		googlepolicy.TransformStageRemove,
		googlepolicy.TransformStageRedact,
	} {
		if p.TransformTraceStage(stage, ctx) == googlepolicy.TransformModified {
			modified = true
		}
	}
	if !modified {
		return googlepolicy.TransformNoMatch
	}
	return googlepolicy.TransformModified
}

func compileAdd(a *policyv1.TraceAddition) (compiledAction, error) {
	if a == nil {
		return nil, ErrMissingAction
	}
	if hasUnknownFields(a.ProtoReflect()) {
		return nil, ErrUnsupportedAction
	}
	target := a.GetTarget()
	if target == nil || target.Target == nil {
		return nil, ErrMissingTarget
	}

	var val *policyv1.Value
	switch s := a.GetSource().(type) {
	case *policyv1.TraceAddition_Value:
		if s == nil || s.Value == nil {
			return nil, ErrMissingValue
		}
		val = s.Value
	case nil:
		return nil, ErrMissingValue
	default:
		return nil, fmt.Errorf("%w: %T", ErrUnsupportedAction, s)
	}

	switch t := target.Target.(type) {
	case *policyv1.TraceTargetSelector_SpanAttributePath:
		if t == nil {
			return nil, ErrMissingTarget
		}
		setAttr, err := matcher.CompilePathSetter(t.SpanAttributePath, "span", val, a.GetUpsertEnabled())
		if err != nil {
			return nil, err
		}
		return func(ctx googlepolicy.TraceContext) bool {
			if ctx.Span == (ptrace.Span{}) {
				return false
			}
			return setAttr(ctx.Span.Attributes())
		}, nil

	case *policyv1.TraceTargetSelector_RecordField:
		if t == nil {
			return nil, ErrMissingTarget
		}
		return compileRecordFieldAdd(t.RecordField, val, a.GetUpsertEnabled())

	default:
		return nil, ErrMissingTarget
	}
}

func compileRecordFieldAdd(field policyv1.SpanRecordField, val *policyv1.Value, upsert bool) (compiledAction, error) {
	switch field {
	case policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME:
		s, err := requireStringValue(val, "span record field NAME")
		if err != nil {
			return nil, err
		}
		return func(ctx googlepolicy.TraceContext) bool {
			if ctx.Span == (ptrace.Span{}) {
				return false
			}
			if !upsert && ctx.Span.Name() != "" {
				return false
			}
			ctx.Span.SetName(s)
			return true
		}, nil

	case policyv1.SpanRecordField_SPAN_RECORD_FIELD_TRACE_ID,
		policyv1.SpanRecordField_SPAN_RECORD_FIELD_SPAN_ID,
		policyv1.SpanRecordField_SPAN_RECORD_FIELD_PARENT_SPAN_ID,
		policyv1.SpanRecordField_SPAN_RECORD_FIELD_KIND:
		return nil, fmt.Errorf("%w: %s", ErrImmutableField, field)

	case policyv1.SpanRecordField_SPAN_RECORD_FIELD_UNSPECIFIED:
		return nil, errors.New("span record field cannot be unspecified")

	default:
		return nil, fmt.Errorf("%w: unrecognized span record field %d", ErrUnsupportedAction, field)
	}
}

func compileRemove(a *policyv1.TraceRemoval) (compiledAction, error) {
	if a == nil {
		return nil, ErrMissingTarget
	}
	if hasUnknownFields(a.ProtoReflect()) {
		return nil, ErrUnsupportedAction
	}
	if a.Target == nil || a.Target.Target == nil {
		return nil, ErrMissingTarget
	}

	switch t := a.Target.Target.(type) {
	case *policyv1.TraceAttributeSelector_SpanAttributePath:
		if t == nil {
			return nil, ErrMissingTarget
		}
		rmAttr, err := matcher.CompilePathRemover(t.SpanAttributePath, "span")
		if err != nil {
			return nil, err
		}
		return func(ctx googlepolicy.TraceContext) bool {
			if ctx.Span == (ptrace.Span{}) {
				return false
			}
			return rmAttr(ctx.Span.Attributes())
		}, nil

	default:
		return nil, ErrMissingTarget
	}
}

func compileRename(a *policyv1.TraceRenaming) (compiledAction, error) {
	if a == nil {
		return nil, ErrMissingAction
	}
	if hasUnknownFields(a.ProtoReflect()) {
		return nil, ErrUnsupportedAction
	}
	if a.Source == nil || a.Source.Target == nil {
		return nil, ErrMissingSource
	}
	if a.Target == nil || a.Target.Target == nil {
		return nil, ErrMissingTarget
	}

	var srcAttrPath *policyv1.AttributePath
	switch s := a.Source.Target.(type) {
	case *policyv1.TraceAttributeSelector_SpanAttributePath:
		if s == nil {
			return nil, ErrMissingSource
		}
		srcAttrPath = s.SpanAttributePath
	default:
		return nil, ErrMissingSource
	}

	var tgtAttrPath *policyv1.AttributePath
	switch t := a.Target.Target.(type) {
	case *policyv1.TraceAttributeSelector_SpanAttributePath:
		if t == nil {
			return nil, ErrMissingTarget
		}
		tgtAttrPath = t.SpanAttributePath
	default:
		return nil, ErrMissingTarget
	}

	srcSteps, err := matcher.CompilePath(srcAttrPath, "span")
	if err != nil {
		return nil, err
	}
	tgtSteps, err := matcher.CompilePath(tgtAttrPath, "span")
	if err != nil {
		return nil, err
	}

	if slices.Equal(srcAttrPath.GetSegments(), tgtAttrPath.GetSegments()) {
		return func(_ googlepolicy.TraceContext) bool {
			return false
		}, nil
	}
	if isPathPrefix(srcAttrPath.GetSegments(), tgtAttrPath.GetSegments()) {
		return nil, errors.New("rename source cannot be an ancestor of target")
	}
	if isPathPrefix(tgtAttrPath.GetSegments(), srcAttrPath.GetSegments()) {
		return nil, errors.New("rename target cannot be an ancestor of source")
	}

	removeSource, err := matcher.CompilePathRemover(srcAttrPath, "span")
	if err != nil {
		return nil, err
	}

	writeTarget, err := matcher.CompilePathValueSetter(tgtAttrPath, "span", a.GetUpsertEnabled())
	if err != nil {
		return nil, err
	}

	upsert := a.GetUpsertEnabled()

	return func(ctx googlepolicy.TraceContext) bool {
		if ctx.Span == (ptrace.Span{}) {
			return false
		}

		attrs := ctx.Span.Attributes()
		srcVal, ok := matcher.EvalPathValue(attrs, srcSteps)
		if !ok {
			return false
		}

		if !upsert && matcher.PathExists(attrs, tgtSteps) {
			return false
		}

		if !writeTarget(attrs, srcVal) {
			return false
		}
		removeSource(attrs)
		return true
	}, nil
}

func compileRedact(a *policyv1.TraceRedaction) (compiledAction, error) {
	if a == nil {
		return nil, ErrMissingAction
	}
	if hasUnknownFields(a.ProtoReflect()) {
		return nil, ErrUnsupportedAction
	}
	target := a.GetTarget()
	if target == nil || target.Target == nil {
		return nil, ErrMissingTarget
	}

	var (
		isSpanAttr    bool
		isRecordField bool
		steps         []matcher.PathStep
		recordField   policyv1.SpanRecordField
	)
	switch t := target.Target.(type) {
	case *policyv1.TraceTargetSelector_SpanAttributePath:
		if t == nil {
			return nil, ErrMissingTarget
		}
		var err error
		steps, err = matcher.CompilePath(t.SpanAttributePath, "span")
		if err != nil {
			return nil, err
		}
		isSpanAttr = true
	case *policyv1.TraceTargetSelector_RecordField:
		if t == nil {
			return nil, ErrMissingTarget
		}
		recordField = t.RecordField
		isRecordField = true
	default:
		return nil, ErrMissingTarget
	}

	var (
		hasRegex bool
		regex    string
	)
	switch p := a.GetPattern().(type) {
	case nil:
	case *policyv1.TraceRedaction_Regex:
		if p == nil || p.Regex == "" {
			return nil, ErrEmptyRedactRegex
		}
		hasRegex = true
		regex = p.Regex
	default:
		return nil, fmt.Errorf("%w: %T", ErrUnsupportedAction, p)
	}
	replacement := DefaultRedactionReplacement
	switch m := a.GetMask().(type) {
	case nil:
	case *policyv1.TraceRedaction_Replacement:
		if m != nil {
			replacement = m.Replacement
		}
	default:
		return nil, fmt.Errorf("%w: %T", ErrUnsupportedAction, m)
	}
	redactStr, err := matcher.CompileStringRedactor(regex, replacement)
	var unsupportedErr error
	if err != nil {
		if !errors.Is(err, matcher.ErrUnsupportedRE2Syntax) {
			return nil, err
		}
		unsupportedErr = fmt.Errorf("%w: %w", googlepolicy.ErrPolicyUnsupportedRegex, err)
	}

	switch {
	case isSpanAttr:
		if unsupportedErr != nil {
			return nil, unsupportedErr
		}
		return func(ctx googlepolicy.TraceContext) bool {
			if ctx.Span == (ptrace.Span{}) {
				return false
			}
			val, ok := matcher.EvalPathValue(ctx.Span.Attributes(), steps)
			if !ok {
				return false
			}
			return redactAnyValue(val, hasRegex, redactStr, replacement)
		}, nil

	case isRecordField:
		action, recErr := compileRecordFieldRedact(recordField, redactStr)
		if recErr != nil {
			return nil, recErr
		}
		if unsupportedErr != nil {
			return nil, unsupportedErr
		}
		return action, nil

	default:
		return nil, ErrMissingTarget
	}
}

func redactAnyValue(val pcommon.Value, hasRegex bool, redactStr func(string) (string, bool), replacement string) bool {
	if hasRegex {
		if val.Type() != pcommon.ValueTypeStr {
			return false
		}
		redacted, modified := redactStr(val.Str())
		if !modified {
			return false
		}
		val.SetStr(redacted)
		return true
	}
	if val.Type() == pcommon.ValueTypeEmpty {
		return false
	}
	if val.Type() == pcommon.ValueTypeStr && val.Str() == replacement {
		return false
	}
	val.SetStr(replacement)
	return true
}

func compileRecordFieldRedact(field policyv1.SpanRecordField, redactStr func(string) (string, bool)) (compiledAction, error) {
	switch field {
	case policyv1.SpanRecordField_SPAN_RECORD_FIELD_NAME:
		return func(ctx googlepolicy.TraceContext) bool {
			if ctx.Span == (ptrace.Span{}) {
				return false
			}
			name := ctx.Span.Name()
			if name == "" {
				return false
			}
			redacted, modified := redactStr(name)
			if !modified {
				return false
			}
			ctx.Span.SetName(redacted)
			return true
		}, nil

	case policyv1.SpanRecordField_SPAN_RECORD_FIELD_TRACE_ID,
		policyv1.SpanRecordField_SPAN_RECORD_FIELD_SPAN_ID,
		policyv1.SpanRecordField_SPAN_RECORD_FIELD_PARENT_SPAN_ID,
		policyv1.SpanRecordField_SPAN_RECORD_FIELD_KIND:
		return nil, fmt.Errorf("%w: span record field %s is not supported as a redact target", ErrImmutableField, field)

	case policyv1.SpanRecordField_SPAN_RECORD_FIELD_UNSPECIFIED:
		return nil, errors.New("span record field cannot be unspecified")

	default:
		return nil, fmt.Errorf("%w: unrecognized span record field %d", ErrUnsupportedAction, field)
	}
}

func isPathPrefix(prefix, full []string) bool {
	if len(prefix) >= len(full) {
		return false
	}
	for i, seg := range prefix {
		if seg != full[i] {
			return false
		}
	}
	return true
}

func requireStringValue(val *policyv1.Value, targetName string) (string, error) {
	if val == nil || val.GetKind() == nil {
		return "", ErrMissingValue
	}
	sv, ok := val.GetKind().(*policyv1.Value_StringValue)
	if !ok {
		return "", fmt.Errorf("%s requires a string value", targetName)
	}
	if sv == nil {
		return "", ErrMissingValue
	}
	return sv.StringValue, nil
}

// hasUnknownFields recursively reports whether m or any populated nested
// sub-message contains unrecognized protobuf wire fields.
func hasUnknownFields(m protoreflect.Message) bool {
	if m == nil || !m.IsValid() {
		return false
	}
	if len(m.GetUnknown()) > 0 {
		return true
	}
	var found bool
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.IsList():
			if fd.Kind() == protoreflect.MessageKind || fd.Kind() == protoreflect.GroupKind {
				list := v.List()
				for i := 0; i < list.Len(); i++ {
					if hasUnknownFields(list.Get(i).Message()) {
						found = true
						return false
					}
				}
			}
		case fd.IsMap():
			valKind := fd.MapValue().Kind()
			if valKind == protoreflect.MessageKind || valKind == protoreflect.GroupKind {
				v.Map().Range(func(_ protoreflect.MapKey, mv protoreflect.Value) bool {
					if hasUnknownFields(mv.Message()) {
						found = true
						return false
					}
					return true
				})
				if found {
					return false
				}
			}
		case fd.Kind() == protoreflect.MessageKind || fd.Kind() == protoreflect.GroupKind:
			if hasUnknownFields(v.Message()) {
				found = true
				return false
			}
		}
		return true
	})
	return found
}
