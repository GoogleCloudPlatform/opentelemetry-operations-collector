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
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/components/google-built-opentelemetry-collector/processor/googlepolicyprocessor"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/components/google-built-opentelemetry-collector/provider/googlecontrolplaneprovider/policies/gcpdestination"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/components/google-built-opentelemetry-collector/provider/googlecontrolplaneprovider/policies/selfmetrics"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/event"
	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy"
	_ "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/filelogsource"
	_ "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/hostmetricssource"
	_ "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/iissource"
	_ "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/journaldsource"
	_ "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/logfilter"
	_ "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/logtransform"
	_ "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/metricfilter"
	_ "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/otlpsource"
	_ "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/tracefilter"
	_ "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/tracesampling"
	_ "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/tracetransform"
	_ "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/udplogsource"
	_ "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy/windowseventlogsource"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/collector/otelcol"
	"go.opentelemetry.io/collector/pipeline"
	"go.opentelemetry.io/collector/service"
	"go.opentelemetry.io/collector/service/extensions"
	"go.opentelemetry.io/collector/service/pipelines"
	"go.uber.org/zap"
)

const (
	schemeName               = "googlecontrolplane"
	mergeAppendFeatureGateID = "confmap.enableMergeAppendOption"
)

var (
	// ErrURINotSupported is returned when the URI scheme does not match googlecontrolplane.
	ErrURINotSupported = errors.New("uri is not supported by googlecontrolplane provider")

	ErrURIInvalidScheme = errors.New("uri had an invalid confmap scheme")

	ErrURINoScheme = errors.New("uri had no scheme")

	ErrURIInvalidInnerURI = errors.New("uri is invalid")

	ErrURIInvalidInnerScheme = errors.New("inner scheme is unsupported")

	ErrURIMissingProtocol = errors.New("not protocol was specified")

	// ErrEmptyURI is returned when the URI is empty or missing a target.
	ErrEmptyURI = errors.New("uri cannot be empty")

	ErrManagerAlreadyConfigured = errors.New("the provider is already configured to manage policies")

	ErrMultipleDestinationPolicies = errors.New("more than one destination policy found")
)

var (
	BuiltInDestinationPolicy = &gcpdestination.GCPDestinationPolicy{Name: "default_gcp_destination"}
	BuiltInSelfMetricsPolicy = &selfmetrics.SelfMetricsPolicy{Name: "default_self_metrics", Port: 18888}
)

const (
	innerSchemeFile      = "file"
	innerSchemeComponent = "component"
	innerSchemeXDS       = "xds"
)

var _ confmap.Provider = (*provider)(nil)

type endpointProbingSourcePolicy interface {
	googlepolicy.SourcePolicy
	ProbeEndpoints(ctx context.Context) error
}

// probeSourceEndpointsFunc checks whether a source policy's listening endpoints
// are available on first activation. Overridable in unit tests.
var probeSourceEndpointsFunc = func(ctx context.Context, p endpointProbingSourcePolicy) error {
	return p.ProbeEndpoints(ctx)
}

type consolidatedSourcePolicy struct {
	policy    googlepolicy.SourcePolicy
	policyIDs []string
}

func sourcePolicyReceiversActive(lastConf map[string]any, sp googlepolicy.SourcePolicy) bool {
	if lastConf == nil {
		return false
	}
	receivers, ok := lastConf["receivers"].(map[string]any)
	if !ok {
		return false
	}
	allIDs := make([]component.ID, 0, len(sp.LogReceiverIDs())+len(sp.MetricReceiverIDs())+len(sp.TraceReceiverIDs()))
	allIDs = append(allIDs, sp.LogReceiverIDs()...)
	allIDs = append(allIDs, sp.MetricReceiverIDs()...)
	allIDs = append(allIDs, sp.TraceReceiverIDs()...)
	if len(allIDs) == 0 {
		return false
	}
	for _, id := range allIDs {
		if _, exists := receivers[id.String()]; !exists {
			return false
		}
	}
	return true
}

type provider struct {
	logger *zap.Logger

	evalMu sync.Mutex

	mu          sync.Mutex
	stopped     bool
	notified    bool
	registered  bool
	cachedRet   *confmap.Retrieved
	cachedRevID string
	manager     googlepolicy.Manager
	watcher     confmap.WatcherFunc
	lastCtx     context.Context
	lastConf    map[string]any
	watcherCh   googlepolicy.WatcherChannel
	stopCh      chan struct{}
	stopOnce    sync.Once
	wg          sync.WaitGroup
}

// NewFactory returns a new confmap.ProviderFactory that creates a Google Control Plane configuration provider.
func NewFactory() confmap.ProviderFactory {
	return confmap.NewProviderFactory(newProvider)
}

func newProvider(set confmap.ProviderSettings) confmap.Provider {
	return &provider{
		logger: set.Logger,
	}
}

// mergeAppendEnabled reports whether confmap.enableMergeAppendOption is
// currently enabled.
func mergeAppendEnabled() bool {
	enabled := false
	featuregate.GlobalRegistry().VisitAll(func(g *featuregate.Gate) {
		if g.ID() == mergeAppendFeatureGateID {
			enabled = g.IsEnabled()
		}
	})
	return enabled
}

// enableMergeAppend turns on confmap.enableMergeAppendOption so confmap.Merge
// appends and deduplicates service::extensions, service::**::receivers and
// service::**::exporters instead of replacing them. The configuration this
// provider generates depends on it, both for the policies it merges together
// and for other config sources (e.g. file:) layered on top.
//
// It is called from Retrieve rather than when the provider is created: the
// Collector creates every registered provider at startup, and a Collector that
// never retrieves a googlecontrolplane: URI must keep the default merge
// behavior.
//
// The gate is process wide and stays enabled once set. Config sources listed
// before the first googlecontrolplane: URI are merged before this runs, so list
// that URI first for the gate to apply to every source.
func (p *provider) enableMergeAppend() {
	if mergeAppendEnabled() {
		return
	}
	if err := featuregate.GlobalRegistry().Set(mergeAppendFeatureGateID, true); err != nil {
		if p.logger != nil {
			p.logger.Warn("failed to enable confmap merge append feature gate", zap.Error(err))
		}
		return
	}
	if p.logger != nil {
		p.logger.Info("enabled feature gate required by the googlecontrolplane provider", zap.String("feature_gate", mergeAppendFeatureGateID))
	}
}

func (p *provider) recordPolicyEvaluateError(ctx context.Context, policyID string, ps *googlepolicy.PolicySet, err error, extraOpts ...event.PolicyEvaluateErrorEventOption) {
	if p.logger == nil {
		return
	}
	var policySetID, revisionID string
	if ps != nil {
		policySetID = ps.PolicySetID
		revisionID = ps.RevisionID
	}
	opts := make([]event.PolicyEvaluateErrorEventOption, 0, 2+len(extraOpts))
	opts = append(opts,
		event.WithPolicyEvaluateErrorEventContext(ctx),
		event.WithPolicyEvaluateErrorEventErrorType(googlepolicy.ClassifyPolicyError(err)),
	)
	opts = append(opts, extraOpts...)
	event.RecordPolicyEvaluateErrorEvent(
		p.logger,
		err,
		policyID,
		policySetID,
		revisionID,
		opts...,
	)
}

func (p *provider) recordPolicySetInvalid(ctx context.Context, ps *googlepolicy.PolicySet, err error) {
	if p.logger == nil {
		return
	}
	var policySetID, revisionID string
	if ps != nil {
		policySetID = ps.PolicySetID
		revisionID = ps.RevisionID
	}
	event.RecordPolicySetInvalidEvent(
		p.logger,
		err,
		policySetID,
		revisionID,
		event.WithPolicySetInvalidEventContext(ctx),
	)
}

// Retrieve retrieves the configuration from the Google Control Plane provider for the given URI.
func (p *provider) Retrieve(ctx context.Context, uri string, watcher confmap.WatcherFunc) (*confmap.Retrieved, error) {
	// Try to generate a Collector ID. If it already exists, this is a no-op.
	if err := GenerateCollectorID(); err != nil {
		return nil, err
	}

	confmapScheme, uri, found := strings.Cut(uri, ":")
	if !found {
		return nil, fmt.Errorf("%q: %w: %w", uri, ErrURINotSupported, ErrURINoScheme)
	}
	if confmapScheme != schemeName {
		return nil, fmt.Errorf("%q: %w: %w: %s", uri, ErrURINotSupported, ErrURIInvalidScheme, confmapScheme)
	}

	if uri == "" {
		return nil, ErrEmptyURI
	}

	target, err := url.Parse(uri)
	if err != nil {
		return nil, fmt.Errorf("%q: %w: %w", uri, ErrURIInvalidInnerURI, err)
	}

	p.enableMergeAppend()

	p.mu.Lock()
	manager := p.manager
	p.mu.Unlock()

	// If there is already a manager and a Retrieve is requested, it can be because:
	//
	// * some other provider has triggered a full confmap resolution (the URI will be the same)
	// * the user configured two `googlecontrolplane` providers with different URIs
	//
	// The user can configure as many `component://` URIs as they want, but if it's anything
	// else we need to disambiguate between the two cases above, and fail if the user is trying
	// to configure additional policy source URIs.
	if target.Scheme != innerSchemeComponent && manager != nil {
		if manager.URI().String() != target.String() {
			return nil, fmt.Errorf("%q: %w: %s", uri, ErrManagerAlreadyConfigured, target)
		}
		ret, err := p.getOrEvaluateActivePolicySet(ctx)
		if err != nil {
			return nil, err
		}
		p.register()
		p.setupWatcher(watcher, ctx, ret)
		return ret, nil
	}

	switch target.Scheme {
	case innerSchemeFile:
		mgr, err := googlepolicy.NewFilePolicyManager(p.logger, target)
		if err != nil {
			return nil, fmt.Errorf("%q: %w", uri, err)
		}
		if err := mgr.Start(); err != nil {
			return nil, fmt.Errorf("%q: %w", uri, err)
		}
		p.mu.Lock()
		p.manager = mgr
		p.mu.Unlock()
	case innerSchemeXDS:
		// The manager derives everything else it needs -- control plane address,
		// fleet ID and project -- from the URI itself.
		mgr, err := googlepolicy.NewXDSPolicyManager(p.logger, target, CollectorID)
		if err != nil {
			return nil, fmt.Errorf("%q: %w", uri, err)
		}
		// Start does not block on the control plane being reachable; an
		// unreachable one is retried in the background so the collector can
		// still come up on its built-in policies.
		if err := mgr.Start(); err != nil {
			return nil, fmt.Errorf("%q: %w", uri, err)
		}
		p.mu.Lock()
		p.manager = mgr
		p.mu.Unlock()
	case innerSchemeComponent:
	default:
		return nil, fmt.Errorf("%q: %w: %s", uri, ErrURIInvalidInnerScheme, target.Scheme)
	}

	ret, err := p.getOrEvaluateActivePolicySet(ctx)
	if err != nil {
		return nil, err
	}

	p.register()
	p.setupWatcher(watcher, ctx, ret)
	return ret, nil
}

func (p *provider) getOrEvaluateActivePolicySet(ctx context.Context) (*confmap.Retrieved, error) {
	p.mu.Lock()
	if p.cachedRet != nil && p.cachedRevID == googlepolicy.ActivePolicySetRevisionID() {
		ret := p.cachedRet
		p.cachedRet = nil
		p.cachedRevID = ""
		p.mu.Unlock()
		return ret, nil
	}
	if p.cachedRet != nil {
		// A reload was triggered and the previous service is shutting down or has
		// shut down; clear lastConf so first-activation endpoint probes run fresh
		// rather than trusting pre-shutdown receiver ownership.
		p.lastConf = nil
	}
	p.cachedRet = nil
	p.cachedRevID = ""
	p.mu.Unlock()

	return p.evaluateActivePolicySet(ctx)
}

func (p *provider) evaluateActivePolicySet(ctx context.Context) (*confmap.Retrieved, error) {
	p.evalMu.Lock()
	defer p.evalMu.Unlock()

	if ctx == nil {
		ctx = context.Background()
	}

	collectorID := CollectorID
	if v, ok := ctx.Value("COLLECTOR_ID").(string); ok && v != "" {
		collectorID = v
	}

	p.mu.Lock()
	manager := p.manager
	lastConf := p.lastConf
	p.mu.Unlock()

	// When the active policy manager implements FleetMetadataProvider (such as
	// xdsPolicyManager), its resolved FleetID() and ProjectID() are authoritative
	// so the xDS node identity and the collector's self-telemetry attribution
	// never diverge. Non-xDS sources (such as file: or component: URIs) have no
	// control plane to agree with, so the fleet ID is reported as given:
	// environment, then context, then the URI.
	fleetID := os.Getenv("FLEET_ID")
	if v, ok := ctx.Value("FLEET_ID").(string); ok && v != "" {
		fleetID = v
	}

	var projectID string
	if v, ok := ctx.Value(googlepolicy.ContextKeyProjectID).(string); ok && v != "" {
		projectID = v
	}

	var region string
	if v, ok := ctx.Value("REGION").(string); ok && v != "" {
		region = v
	}

	if fleetMgr, ok := manager.(googlepolicy.FleetMetadataProvider); ok {
		if fleetMgr.FleetID() != "" {
			fleetID = fleetMgr.FleetID()
		}
		if projectID == "" {
			projectID = fleetMgr.ProjectID()
		}
		if region == "" {
			region = fleetMgr.Region()
		}
	} else if manager != nil && manager.URI() != nil {
		if fleetID == "" {
			fleetID = googlepolicy.FleetIDFromURI(manager.URI())
		}
		if projectID == "" {
			// A numeric value in ?project= is a GCP project number for the xdstp://
			// resource subscription, not an alphanumeric project ID. Leave PROJECT_ID
			// unset in that case so the self-metrics pipeline populates gcp.project_id
			// from the GCE resource detector's cloud.account.id.
			if candidate := manager.URI().Query().Get(googlepolicy.ProjectQueryParam); !googlepolicy.IsNumericProject(candidate) {
				projectID = candidate
			}
		}
	}

	if fleetID != "" {
		ctx = context.WithValue(ctx, "FLEET_ID", fleetID)
	}
	if projectID != "" {
		ctx = context.WithValue(ctx, googlepolicy.ContextKeyProjectID, projectID)
	}
	if region == "" {
		// Non-xDS sources have no control plane subscription to agree with; use
		// the location of a full Fleet resource name, then the environment.
		region = nonXDSRegion(fleetID)
	}
	if region != "" {
		ctx = context.WithValue(ctx, "REGION", region)
	}

	for {
		_, _, failed := googlepolicy.TakeActiveFailedPolicies()
		activePolicySet := googlepolicy.ActivePolicySet()
		isBuiltinFallback := activePolicySet == nil
		if isBuiltinFallback {
			activePolicySet = &googlepolicy.PolicySet{}
		} else if len(failed) > 0 {
			activePolicySet.FailedPolicies = failed
		}

		ret, isBuiltinErr, err := p.evaluatePolicySet(ctx, collectorID, fleetID, activePolicySet, lastConf)
		if err == nil {
			if !isBuiltinFallback && manager != nil {
				manager.PolicyEvaluationResult(activePolicySet.RevisionID, nil)
			}
			return ret, nil
		}

		if isBuiltinErr {
			return nil, err
		}

		if !isBuiltinFallback && manager != nil {
			manager.PolicyEvaluationResult(activePolicySet.RevisionID, err)
		}

		if isBuiltinFallback {
			return nil, err
		}

		googlepolicy.RollbackActivePolicySet()
	}
}

func (p *provider) evaluatePolicySet(ctx context.Context, collectorID string, fleetID string, activePolicySet *googlepolicy.PolicySet, lastConf map[string]any) (*confmap.Retrieved, bool, error) {
	for _, fp := range activePolicySet.FailedPolicies {
		var extraOpts []event.PolicyEvaluateErrorEventOption
		if fp.Class != "" {
			extraOpts = append(extraOpts, event.WithPolicyEvaluateErrorEventPolicyClass(event.PolicyClass(fp.Class)))
		}
		p.recordPolicyEvaluateError(ctx, fp.ID, activePolicySet, fp.Err, extraOpts...)
	}

	// Root conf object, each policy evaluation will merge into this confmap.
	conf := confmap.New()

	// Load any destination policies from activePolicySet. There can be 0 or 1. If there are more than
	// that, return an error.
	destPolicies := activePolicySet.LoadPoliciesOfClass(googlepolicy.PolicyClassDestination)
	if len(destPolicies) > 1 {
		err := fmt.Errorf("%w: found %d destination policies", ErrMultipleDestinationPolicies, len(destPolicies))
		p.recordPolicySetInvalid(ctx, activePolicySet, err)
		return nil, false, err
	}

	var destPolicy googlepolicy.DestinationPolicy
	var destConf *confmap.Conf

	if len(destPolicies) == 1 {
		var err error
		destPolicy, destConf, err = p.evaluateDestinationPolicy(ctx, destPolicies[0])
		if err != nil {
			p.recordPolicyEvaluateError(ctx, destPolicies[0].PolicyName(), activePolicySet, err, event.WithPolicyEvaluateErrorEventPolicyClass(event.PolicyClassDestination))
			destPolicy = nil
		} else if err := conf.Merge(destConf); err != nil {
			err = fmt.Errorf("failed to merge config for destination policy %q: %w", destPolicy.PolicyName(), err)
			p.recordPolicyEvaluateError(ctx, destPolicy.PolicyName(), activePolicySet, err, event.WithPolicyEvaluateErrorEventPolicyClass(event.PolicyClassDestination))
			destPolicy = nil
		}
	}

	if destPolicy == nil {
		var err error
		destPolicy, destConf, err = p.evaluateDestinationPolicy(ctx, BuiltInDestinationPolicy)
		if err != nil {
			p.recordPolicyEvaluateError(ctx, BuiltInDestinationPolicy.PolicyName(), nil, err, event.WithPolicyEvaluateErrorEventPolicyClass(event.PolicyClassDestination))
			return nil, true, err
		}
		if err := conf.Merge(destConf); err != nil {
			err = fmt.Errorf("failed to merge config for destination policy %q: %w", BuiltInDestinationPolicy.PolicyName(), err)
			p.recordPolicyEvaluateError(ctx, BuiltInDestinationPolicy.PolicyName(), nil, err, event.WithPolicyEvaluateErrorEventPolicyClass(event.PolicyClassDestination))
			return nil, true, err
		}
	}

	googlePolicyFactory := googlepolicyprocessor.NewFactory()
	googlePolicyID := component.NewID(googlePolicyFactory.Type())

	googlePolicyConf := &otelcol.Config{
		Processors: map[component.ID]component.Config{
			googlePolicyID: googlePolicyFactory.CreateDefaultConfig(),
		},
	}
	gpCm := confmap.New()
	if err := gpCm.Marshal(googlePolicyConf); err != nil {
		return nil, true, fmt.Errorf("failed to marshal googlepolicy processor config: %w", err)
	}
	if err := conf.Merge(cleanConf(gpCm)); err != nil {
		return nil, true, fmt.Errorf("failed to merge googlepolicy processor config: %w", err)
	}

	preProcessLogIDs := append([]component.ID{googlePolicyID}, destPolicy.PreProcessLogIDs()...)
	preProcessMetricIDs := append([]component.ID{googlePolicyID}, destPolicy.PreProcessMetricIDs()...)
	preProcessTraceIDs := append([]component.ID{googlePolicyID}, destPolicy.PreProcessTraceIDs()...)

	// Configure resource detection and transform for canonical workload pipelines
	rdType, _ := component.NewType("resource_detection")
	rdID := component.NewIDWithName(rdType, "googlecontrolplane")
	rdCfg := googlepolicy.WorkloadResourceDetectionProcessorConfig()

	transformType, _ := component.NewType("transform")
	transformID := component.NewIDWithName(transformType, "googlecontrolplane")
	logResourceStatements := workloadResourceStatements(stringFromContext(ctx, googlepolicy.ContextKeyProjectID), stringFromContext(ctx, "REGION"))
	// Strip gcp.telemetry_type from canonical workload metrics and traces so a
	// log-routing value supplied via OTEL_RESOURCE_ATTRIBUTES applies only to
	// logs/googlecontrolplane and does not cause telemetry.googleapis.com to
	// reject metrics or traces.
	nonLogResourceStatements := append(append([]string(nil), logResourceStatements...), googlepolicy.DeleteTelemetryTypeStatement)
	transformCfg := map[string]any{
		"error_mode": "ignore",
		"log_statements": []map[string]any{
			{
				"context":    "resource",
				"statements": logResourceStatements,
			},
		},
		"metric_statements": []map[string]any{
			{
				"context":    "resource",
				"statements": nonLogResourceStatements,
			},
		},
		"trace_statements": []map[string]any{
			{
				"context":    "resource",
				"statements": nonLogResourceStatements,
			},
		},
	}

	workloadProcessorsConf := &otelcol.Config{
		Processors: map[component.ID]component.Config{
			rdID:        component.Config(rdCfg),
			transformID: component.Config(transformCfg),
		},
	}
	wpCm := confmap.New()
	if err := wpCm.Marshal(workloadProcessorsConf); err != nil {
		return nil, true, fmt.Errorf("failed to marshal workload resource processors config: %w", err)
	}
	if err := conf.Merge(cleanConf(wpCm)); err != nil {
		return nil, true, fmt.Errorf("failed to merge workload resource processors config: %w", err)
	}

	// Fallback nop receiver for canonical pipelines, allowing local config.yaml to append receivers
	nopType, _ := component.NewType("nop")
	nopReceiverID := component.NewIDWithName(nopType, "googlecontrolplane")
	nopConf := &otelcol.Config{
		Receivers: map[component.ID]component.Config{
			nopReceiverID: map[string]any{},
		},
	}
	nopCm := confmap.New()
	if err := nopCm.Marshal(nopConf); err != nil {
		return nil, true, fmt.Errorf("failed to marshal nop receiver config: %w", err)
	}
	if err := conf.Merge(cleanConf(nopCm)); err != nil {
		return nil, true, fmt.Errorf("failed to merge nop receiver config: %w", err)
	}

	activeLogReceivers := []component.ID{nopReceiverID}
	activeMetricReceivers := []component.ID{nopReceiverID}
	activeTraceReceivers := []component.ID{nopReceiverID}

	// Load all source policies from the active policy set.
	sourcePolicies := p.consolidateSourcePolicies(ctx, activePolicySet, activePolicySet.LoadPoliciesOfClass(googlepolicy.PolicyClassSource))

	appliedSelfMetrics := false
	for _, entry := range sourcePolicies {
		srcPolicy := entry.policy
		recordSourceErr := func(prefix string, err error) {
			for _, policyID := range entry.policyIDs {
				wrapped := err
				if prefix != "" {
					wrapped = fmt.Errorf("%s %q: %w", prefix, policyID, err)
				}
				p.recordPolicyEvaluateError(ctx, policyID, activePolicySet, wrapped, event.WithPolicyEvaluateErrorEventPolicyClass(event.PolicyClassSource))
			}
		}

		if dedicated, ok := srcPolicy.(googlepolicy.DedicatedPipelineSourcePolicy); ok {
			policyConf, err := p.evaluateDedicatedSourcePolicy(ctx, collectorID, fleetID, dedicated, destPolicy, preProcessLogIDs, preProcessMetricIDs, preProcessTraceIDs)
			if err != nil {
				recordSourceErr("", err)
				continue
			}
			if err := conf.Merge(policyConf); err != nil {
				recordSourceErr("failed to merge config for source policy", err)
				continue
			}
			if srcPolicy.PolicyType() == selfmetrics.PolicyType {
				appliedSelfMetrics = true
			}
			continue
		}

		if prober, ok := srcPolicy.(endpointProbingSourcePolicy); ok && !sourcePolicyReceiversActive(lastConf, srcPolicy) {
			if err := probeSourceEndpointsFunc(ctx, prober); err != nil {
				recordSourceErr("failed to evaluate source policy", err)
				continue
			}
		}

		policyConf, err := srcPolicy.Evaluate(ctx)
		if err != nil {
			recordSourceErr("failed to evaluate source policy", err)
			continue
		}
		if err := conf.Merge(cleanConf(policyConf)); err != nil {
			recordSourceErr("failed to merge config for source policy", err)
			continue
		}

		activeLogReceivers = append(activeLogReceivers, srcPolicy.LogReceiverIDs()...)
		activeMetricReceivers = append(activeMetricReceivers, srcPolicy.MetricReceiverIDs()...)
		activeTraceReceivers = append(activeTraceReceivers, srcPolicy.TraceReceiverIDs()...)
	}

	// If no custom self_metrics policy was present or if it failed evaluation,
	// fall back to BuiltInSelfMetricsPolicy.
	if !appliedSelfMetrics {
		policyConf, err := p.evaluateDedicatedSourcePolicy(ctx, collectorID, fleetID, BuiltInSelfMetricsPolicy, destPolicy, preProcessLogIDs, preProcessMetricIDs, preProcessTraceIDs)
		if err != nil {
			p.recordPolicyEvaluateError(ctx, BuiltInSelfMetricsPolicy.PolicyName(), nil, err, event.WithPolicyEvaluateErrorEventPolicyClass(event.PolicyClassSource))
			return nil, true, err
		}
		if err := conf.Merge(policyConf); err != nil {
			err = fmt.Errorf("failed to merge config for source policy %q: %w", BuiltInSelfMetricsPolicy.PolicyName(), err)
			p.recordPolicyEvaluateError(ctx, BuiltInSelfMetricsPolicy.PolicyName(), nil, err, event.WithPolicyEvaluateErrorEventPolicyClass(event.PolicyClassSource))
			return nil, true, err
		}
	}

	// Synthesize canonical shared workload pipelines
	canonicalLogsPipelineID := pipeline.NewIDWithName(pipeline.SignalLogs, googlepolicy.CanonicalPipelineName)
	canonicalMetricsPipelineID := pipeline.NewIDWithName(pipeline.SignalMetrics, googlepolicy.CanonicalPipelineName)
	canonicalTracesPipelineID := pipeline.NewIDWithName(pipeline.SignalTraces, googlepolicy.CanonicalPipelineName)

	canonicalLogProcessors := append([]component.ID{rdID, transformID, googlePolicyID}, destPolicy.PreProcessLogIDs()...)
	canonicalMetricProcessors := append([]component.ID{rdID, transformID, googlePolicyID}, destPolicy.PreProcessMetricIDs()...)
	canonicalTraceProcessors := append([]component.ID{rdID, transformID, googlePolicyID}, destPolicy.PreProcessTraceIDs()...)

	storageExtID := googlepolicy.StorageExtensionID
	storageCfg := map[string]any{
		"create_directory": true,
		"directory":        defaultStorageDir(),
	}
	storageExtConf := &otelcol.Config{
		Extensions: map[component.ID]component.Config{
			storageExtID: component.Config(storageCfg),
		},
	}
	storageCm := confmap.New()
	if err := storageCm.Marshal(storageExtConf); err != nil {
		return nil, true, fmt.Errorf("failed to marshal file_storage extension config: %w", err)
	}
	if err := conf.Merge(cleanConf(storageCm)); err != nil {
		return nil, true, fmt.Errorf("failed to merge file_storage extension config: %w", err)
	}

	canonicalServiceConf := &otelcol.Config{
		Service: service.Config{
			Extensions: extensions.Config{storageExtID},
			Pipelines: pipelines.Config{
				canonicalLogsPipelineID: &pipelines.PipelineConfig{
					Receivers:  deduplicateComponentIDs(activeLogReceivers),
					Processors: canonicalLogProcessors,
					Exporters:  destPolicy.ExporterIDs(),
				},
				canonicalMetricsPipelineID: &pipelines.PipelineConfig{
					Receivers:  deduplicateComponentIDs(activeMetricReceivers),
					Processors: canonicalMetricProcessors,
					Exporters:  destPolicy.ExporterIDs(),
				},
				canonicalTracesPipelineID: &pipelines.PipelineConfig{
					Receivers:  deduplicateComponentIDs(activeTraceReceivers),
					Processors: canonicalTraceProcessors,
					Exporters:  destPolicy.ExporterIDs(),
				},
			},
		},
	}
	canonicalCm := confmap.New()
	if err := canonicalCm.Marshal(canonicalServiceConf); err != nil {
		return nil, true, fmt.Errorf("failed to marshal canonical pipelines config: %w", err)
	}
	if err := conf.Merge(cleanConf(canonicalCm)); err != nil {
		return nil, true, fmt.Errorf("failed to merge canonical pipelines config: %w", err)
	}

	// Validate the fully merged confmap.
	if err := confmap.Validate(conf); err != nil {
		err = fmt.Errorf("failed to validate merged configuration: %w", err)
		p.recordPolicySetInvalid(ctx, activePolicySet, err)
		return nil, false, err
	}

	stringMap := conf.ToStringMap()
	splitSharedStorageProcessors(stringMap)
	confMap, _ := escapeDollarSigns(stringMap).(map[string]any)
	ret, err := confmap.NewRetrieved(confMap)
	return ret, false, err
}

func (p *provider) evaluateDestinationPolicy(ctx context.Context, dp googlepolicy.Policy) (googlepolicy.DestinationPolicy, *confmap.Conf, error) {
	destPolicy, ok := dp.(googlepolicy.DestinationPolicy)
	if !ok {
		return nil, nil, fmt.Errorf("destination policy %q does not implement DestinationPolicy", dp.PolicyName())
	}
	destConf, err := destPolicy.Evaluate(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to evaluate destination policy %q: %w", destPolicy.PolicyName(), err)
	}
	return destPolicy, cleanConf(destConf), nil
}

func (p *provider) evaluateDedicatedSourcePolicy(
	ctx context.Context,
	collectorID string,
	fleetID string,
	srcPolicy googlepolicy.DedicatedPipelineSourcePolicy,
	destPolicy googlepolicy.DestinationPolicy,
	preProcessLogIDs []component.ID,
	preProcessMetricIDs []component.ID,
	preProcessTraceIDs []component.ID,
) (*confmap.Conf, error) {
	var sourceConf *confmap.Conf
	var err error

	switch pol := srcPolicy.(type) {
	case *selfmetrics.SelfMetricsPolicy:
		evalCtx := pol.ContextSetup(ctx, collectorID, fleetID)
		sourceConf, err = pol.Evaluate(evalCtx)
		// Self-observability pipelines must bypass user telemetry policies (googlepolicy)
		// so that collector health metrics and policy error events cannot be dropped or mutated.
		preProcessLogIDs = destPolicy.PreProcessLogIDs()
		preProcessMetricIDs = destPolicy.PreProcessMetricIDs()
		preProcessTraceIDs = destPolicy.PreProcessTraceIDs()
	default:
		sourceConf, err = srcPolicy.Evaluate(ctx)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to evaluate source policy %q: %w", srcPolicy.PolicyName(), err)
	}

	policyConf := confmap.New()
	if err := policyConf.Merge(cleanConf(sourceConf)); err != nil {
		return nil, fmt.Errorf("failed to merge config for source policy %q: %w", srcPolicy.PolicyName(), err)
	}

	logsPipelines, err := srcPolicy.LogsPipelines(preProcessLogIDs, destPolicy.ExporterIDs(), destPolicy.ExtensionIDs())
	if err != nil {
		return nil, fmt.Errorf("failed to load logs pipelines for source policy %q: %w", srcPolicy.PolicyName(), err)
	}
	if logsPipelines != nil {
		if err := policyConf.Merge(cleanConf(logsPipelines)); err != nil {
			return nil, fmt.Errorf("failed to merge logs pipelines for source policy %q: %w", srcPolicy.PolicyName(), err)
		}
	}

	metricsPipelines, err := srcPolicy.MetricsPipelines(preProcessMetricIDs, destPolicy.ExporterIDs(), destPolicy.ExtensionIDs())
	if err != nil {
		return nil, fmt.Errorf("failed to load metrics pipelines for source policy %q: %w", srcPolicy.PolicyName(), err)
	}
	if metricsPipelines != nil {
		if err := policyConf.Merge(cleanConf(metricsPipelines)); err != nil {
			return nil, fmt.Errorf("failed to merge metrics pipelines for source policy %q: %w", srcPolicy.PolicyName(), err)
		}
	}

	tracesPipelines, err := srcPolicy.TracesPipelines(preProcessTraceIDs, destPolicy.ExporterIDs(), destPolicy.ExtensionIDs())
	if err != nil {
		return nil, fmt.Errorf("failed to load traces pipelines for source policy %q: %w", srcPolicy.PolicyName(), err)
	}
	if tracesPipelines != nil {
		if err := policyConf.Merge(cleanConf(tracesPipelines)); err != nil {
			return nil, fmt.Errorf("failed to merge traces pipelines for source policy %q: %w", srcPolicy.PolicyName(), err)
		}
	}

	return policyConf, nil
}

func deduplicateComponentIDs(ids []component.ID) []component.ID {
	seen := make(map[component.ID]bool, len(ids))
	result := make([]component.ID, 0, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			result = append(result, id)
		}
	}
	return result
}

// consolidateSourcePolicies groups source policies by policy type and consolidates
// policies that implement ConsolidatableSourcePolicy into a single shared receiver policy,
// preserving all constituent policy IDs for error attribution.
func (p *provider) consolidateSourcePolicies(ctx context.Context, activePolicySet *googlepolicy.PolicySet, policies []googlepolicy.Policy) []consolidatedSourcePolicy {
	groups := make(map[string][]googlepolicy.SourcePolicy)
	var typeOrder []string
	for _, pol := range policies {
		sp, ok := pol.(googlepolicy.SourcePolicy)
		if !ok {
			p.recordPolicyEvaluateError(ctx, pol.PolicyName(), activePolicySet, fmt.Errorf("policy %q does not implement SourcePolicy", pol.PolicyName()), event.WithPolicyEvaluateErrorEventPolicyClass(event.PolicyClassSource))
			continue
		}
		t := sp.PolicyType()
		if _, exists := groups[t]; !exists {
			typeOrder = append(typeOrder, t)
		}
		groups[t] = append(groups[t], sp)
	}

	var consolidated []consolidatedSourcePolicy
	for _, t := range typeOrder {
		group := groups[t]
		if len(group) == 0 {
			continue
		}
		if _, ok := group[0].(googlepolicy.ConsolidatableSourcePolicy); ok && len(group) > 1 {
			var validPolicies []googlepolicy.SourcePolicy
			for _, sp := range group {
				if err := sp.Validate(); err != nil {
					p.recordPolicyEvaluateError(ctx, sp.PolicyName(), activePolicySet, err, event.WithPolicyEvaluateErrorEventPolicyClass(event.PolicyClassSource))
					continue
				}
				validPolicies = append(validPolicies, sp)
			}
			if len(validPolicies) == 0 {
				continue
			}
			if len(validPolicies) == 1 {
				consolidated = append(consolidated, consolidatedSourcePolicy{
					policy:    validPolicies[0],
					policyIDs: []string{validPolicies[0].PolicyName()},
				})
				continue
			}
			consolidatable, ok := validPolicies[0].(googlepolicy.ConsolidatableSourcePolicy)
			if !ok {
				for _, sp := range validPolicies {
					consolidated = append(consolidated, consolidatedSourcePolicy{
						policy:    sp,
						policyIDs: []string{sp.PolicyName()},
					})
				}
				continue
			}
			merged, err := consolidatable.Consolidate(validPolicies)
			if err != nil {
				for _, sp := range validPolicies {
					p.recordPolicyEvaluateError(ctx, sp.PolicyName(), activePolicySet, fmt.Errorf("failed to consolidate %s policies: %w", t, err), event.WithPolicyEvaluateErrorEventPolicyClass(event.PolicyClassSource))
				}
				continue
			}
			ids := make([]string, len(validPolicies))
			for i, sp := range validPolicies {
				ids[i] = sp.PolicyName()
			}
			consolidated = append(consolidated, consolidatedSourcePolicy{
				policy:    merged,
				policyIDs: ids,
			})
		} else {
			for _, sp := range group {
				consolidated = append(consolidated, consolidatedSourcePolicy{
					policy:    sp,
					policyIDs: []string{sp.PolicyName()},
				})
			}
		}
	}
	return consolidated
}

// workloadProjectIDStatementFromAccount stamps gcp.project_id on workload
// telemetry from the cloud.account.id that the gcp resource detector reports.
const workloadProjectIDStatementFromAccount = `set(resource.attributes["gcp.project_id"], resource.attributes["cloud.account.id"]) where resource.attributes["gcp.project_id"] == nil and resource.attributes["cloud.account.id"] != nil`

// stringFromContext returns the string stored in ctx under key, or "".
// evaluateActivePolicySet stores the resolved PROJECT_ID (alphanumeric project
// ID) and REGION there.
func stringFromContext(ctx context.Context, key string) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(key).(string)
	return v
}

// nonXDSRegion returns the region for policy sources that have no xDS
// subscription (file:, component:): the location of fleetID if it is a full
// Fleet resource name, then $CLOUD_REGION / $GOOGLE_CLOUD_REGION, else "".
func nonXDSRegion(fleetID string) string {
	if _, location, _, ok := googlepolicy.ParseFleetResourceName(fleetID); ok {
		return location
	}
	for _, key := range []string{"CLOUD_REGION", "GOOGLE_CLOUD_REGION"} {
		if v := os.Getenv(key); v != "" {
			return v
		}
	}
	return ""
}

// workloadResourceStatements returns the OTTL resource statements that set
// gcp.project_id and cloud.region, which telemetry.googleapis.com requires, on
// workload telemetry in the canonical googlecontrolplane pipelines.
//
// Values from the resource detectors always win, so behavior on Google Cloud
// is unchanged:
//   - gcp.project_id comes from cloud.account.id when the gcp detector reports
//     it; otherwise the project ID the collector resolved for itself (the same
//     one stamped on its own self-metrics) is used as a fallback.
//   - cloud.region falls back to the region the collector resolved for its
//     control plane subscription (the fleet's location) only when none of
//     cloud.region, cloud.availability_zone or location is present, so a
//     detected host region or zone is never replaced.
//
// An explicit value set by the workload or an earlier processor is never
// overwritten.
func workloadResourceStatements(projectID, region string) []string {
	statements := []string{workloadProjectIDStatementFromAccount}
	if projectID != "" {
		statements = append(statements, fmt.Sprintf(
			`set(resource.attributes["gcp.project_id"], %s) where resource.attributes["gcp.project_id"] == nil`,
			strconv.Quote(projectID),
		))
	}
	if stmt := googlepolicy.CloudRegionFallbackStatement(region); stmt != "" {
		statements = append(statements, stmt)
	}
	return statements
}

func cleanConf(c *confmap.Conf) *confmap.Conf {
	if c == nil {
		return confmap.New()
	}
	m := c.ToStringMap()
	cleanNilEntries(m)
	return confmap.NewFromStringMap(m)
}

func cleanNilEntries(m map[string]any) {
	for k, v := range m {
		if v == nil {
			delete(m, k)
			continue
		}
		rv := reflect.ValueOf(v)
		switch rv.Kind() {
		case reflect.Map, reflect.Slice, reflect.Ptr, reflect.Interface:
			if rv.IsNil() {
				delete(m, k)
				continue
			}
		}
		if subMap, ok := v.(map[string]any); ok {
			cleanNilEntries(subMap)
		}
	}
}

// escapeDollarSigns recursively replaces every literal "$" with "$$" across all
// strings in val (and normalizes typed string/map slices and maps to []any and
// map[string]any so upstream confmap.Resolver traverses them).
//
// Upstream confmap.Resolver.Resolve runs expandValueRecursively followed by its
// own escapeDollarSigns pass ("$$" -> "$") on the merged configuration. Doubling
// every "$" ensures that any sequence of k >= 1 dollar signs preceding "{...}"
// becomes 2k dollar signs (so 2k-1, an odd number, precedes "${...}"), which
// confmap treats as an escaped literal rather than a provider URI reference, and
// confmap's unescaping pass then restores the exact original string.
func escapeDollarSigns(val any) any {
	switch v := val.(type) {
	case string:
		return strings.ReplaceAll(v, "$", "$$")
	case []any:
		if v == nil {
			return nil
		}
		nslice := make([]any, len(v))
		for i, x := range v {
			nslice[i] = escapeDollarSigns(x)
		}
		return nslice
	case []string:
		if v == nil {
			return nil
		}
		nslice := make([]any, len(v))
		for i, x := range v {
			nslice[i] = strings.ReplaceAll(x, "$", "$$")
		}
		return nslice
	case []map[string]any:
		if v == nil {
			return nil
		}
		nslice := make([]any, len(v))
		for i, x := range v {
			nslice[i] = escapeDollarSigns(x)
		}
		return nslice
	case map[string]any:
		if v == nil {
			return nil
		}
		nmap := make(map[string]any, len(v))
		for k, x := range v {
			nmap[k] = escapeDollarSigns(x)
		}
		return nmap
	case map[string]string:
		if v == nil {
			return nil
		}
		nmap := make(map[string]any, len(v))
		for k, x := range v {
			nmap[k] = strings.ReplaceAll(x, "$", "$$")
		}
		return nmap
	default:
		return val
	}
}

func (p *provider) register() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.stopped && !p.registered {
		googlepolicy.RegisterProvider()
		p.registered = true
	}
}

func (p *provider) unregister() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.registered {
		googlepolicy.UnregisterProvider()
		p.registered = false
	}
}

func (p *provider) setupWatcher(watcher confmap.WatcherFunc, ctx context.Context, ret *confmap.Retrieved) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped {
		return
	}
	p.watcher = watcher
	p.lastCtx = ctx
	p.notified = false
	if ret != nil {
		if conf, err := ret.AsConf(); err == nil {
			p.lastConf = conf.ToStringMap()
		}
	}
	if p.stopCh == nil && watcher != nil {
		stopCh := make(chan struct{})
		watcherCh := googlepolicy.RegisterWatcherChannel()
		p.stopCh = stopCh
		p.watcherCh = watcherCh
		p.wg.Add(1)
		go p.watchPolicies(stopCh, watcherCh)
	}
}

func (p *provider) watchPolicies(stopCh <-chan struct{}, watcherCh googlepolicy.WatcherChannel) {
	defer p.wg.Done()
	for {
		select {
		case <-stopCh:
			return
		case _, ok := <-watcherCh:
			if !ok {
				return
			}
			select {
			case <-stopCh:
				return
			default:
			}
			p.onPolicySetUpdated()
		}
	}
}

func (p *provider) onPolicySetUpdated() {
	p.mu.Lock()
	if p.stopped || p.notified || p.watcher == nil {
		p.mu.Unlock()
		return
	}
	oldConf := p.lastConf
	ctx := p.lastCtx
	p.mu.Unlock()

	if ctx == nil {
		ctx = context.Background()
	}

	ret, err := p.evaluateActivePolicySet(ctx)
	if err != nil {
		if p.logger != nil {
			p.logger.Warn("failed to evaluate active policy set on update", zap.Error(err))
		}
		return
	}

	newConf, err := ret.AsConf()
	if err != nil {
		if p.logger != nil {
			p.logger.Warn("failed to extract conf from retrieved config on update", zap.Error(err))
		}
		return
	}
	newConfMap := newConf.ToStringMap()

	// Only trigger collector reload if the generated configuration actually changed.
	// If only transformation policies (log_filter, log_transform, etc.) changed,
	// the provider's confmap remains identical and googlepolicyprocessor handles
	// the update in-memory without restarting collector pipelines.
	if reflect.DeepEqual(oldConf, newConfMap) {
		return
	}

	p.mu.Lock()
	if p.stopped || p.notified {
		p.mu.Unlock()
		return
	}
	p.notified = true
	p.cachedRet = ret
	p.cachedRevID = googlepolicy.ActivePolicySetRevisionID()
	watcher := p.watcher
	p.mu.Unlock()

	if p.logger != nil {
		p.logger.Info("detected change in policy-generated collector configuration, triggering reload")
	}
	if watcher != nil {
		watcher(&confmap.ChangeEvent{})
	}
}

// Scheme returns the URI scheme supported by this provider.
func (*provider) Scheme() string {
	return schemeName
}

// Shutdown shuts down the provider and releases any held resources.
func (p *provider) Shutdown(context.Context) error {
	p.stopOnce.Do(func() {
		p.mu.Lock()
		p.stopped = true
		p.cachedRet = nil
		p.cachedRevID = ""
		if p.stopCh != nil {
			close(p.stopCh)
			p.stopCh = nil
		}
		p.mu.Unlock()
		p.wg.Wait()
		if p.watcherCh != nil {
			googlepolicy.UnregisterWatcherChannel(p.watcherCh)
			p.watcherCh = nil
		}
		p.unregister()
	})
	p.mu.Lock()
	manager := p.manager
	p.manager = nil
	p.mu.Unlock()
	if manager != nil {
		manager.Stop()
	}
	return nil
}

// defaultStorageDir returns the GBOC-owned storage directory path for the host OS.
func defaultStorageDir() string {
	if runtime.GOOS == "windows" {
		progData := os.Getenv("ProgramData")
		if progData == "" {
			progData = `C:\ProgramData`
		}
		return filepath.Join(progData, "Google", "OpenTelemetry Collector", "storage")
	}
	return "/var/lib/otelcol-google/storage"
}
