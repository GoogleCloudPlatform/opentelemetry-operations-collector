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

package selfmetrics

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/config/configtelemetry"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/collector/otelcol"
	"go.opentelemetry.io/collector/pipeline"
	"go.opentelemetry.io/collector/receiver/otlpreceiver"
	"go.opentelemetry.io/collector/service"
	"go.opentelemetry.io/collector/service/extensions"
	"go.opentelemetry.io/collector/service/pipelines"
	"go.opentelemetry.io/collector/service/telemetry/otelconftelemetry"
	config "go.opentelemetry.io/contrib/otelconf/v0.3.0"
	"go.uber.org/zap/zapcore"
)

func init() {
	googlepolicy.RegisterPolicyDriver(PolicyType, &googlepolicy.GenericDriver[*SelfMetricsPolicy]{})
}

const PolicyType = "self_metrics"

const contextKeyCollectorID = "COLLECTOR_ID"
const contextKeyFleetID = "FLEET_ID"
const contextKeyRegion = "REGION"

type SelfMetricsPolicy struct {
	Name string `mapstructure:"name"`
	Port int    `mapstructure:"port"`
}

var (
	_ googlepolicy.SourcePolicy                  = (*SelfMetricsPolicy)(nil)
	_ googlepolicy.DedicatedPipelineSourcePolicy = (*SelfMetricsPolicy)(nil)
)

// LogReceiverIDs returns nil because SelfMetricsPolicy manages dedicated pipelines.
func (p *SelfMetricsPolicy) LogReceiverIDs() []component.ID {
	return nil
}

// MetricReceiverIDs returns nil because SelfMetricsPolicy manages dedicated pipelines.
func (p *SelfMetricsPolicy) MetricReceiverIDs() []component.ID {
	return nil
}

// TraceReceiverIDs returns nil because SelfMetricsPolicy manages dedicated pipelines.
func (p *SelfMetricsPolicy) TraceReceiverIDs() []component.ID {
	return nil
}

var (
	ErrNoCollectorID = errors.New("no collector ID found")
	ErrNoFleetID     = errors.New("no fleet ID found")
)

func (p *SelfMetricsPolicy) PolicyName() string {
	return p.Name
}

func (p *SelfMetricsPolicy) PolicyType() string {
	return PolicyType
}

func (p *SelfMetricsPolicy) PolicyClass() googlepolicy.PolicyClass {
	return googlepolicy.PolicyClassSource
}

// Validate checks the fields Evaluate depends on. LoadPolicy calls this for
// every policy that comes through the registry, including ones sent by a
// control plane, so it must report an error rather than panic: a panic here
// takes down the whole collector process on nothing more than a malformed
// remote policy.
func (p *SelfMetricsPolicy) Validate() error {
	if p.Name == "" {
		return errors.New("policy must be named")
	}
	// Evaluate builds a receiver endpoint and the matching telemetry exporter
	// endpoint from this port. Port 0 would bind an arbitrary free port that
	// the exporter's "localhost:0" endpoint could never reach. The port is
	// unused (and nothing is bound) when the telemetry.inProcessReader
	// feature gate is enabled, but it is still validated so a policy stays
	// valid whichever way the collector is started.
	if p.Port < 1 || p.Port > 65535 {
		return fmt.Errorf("port must be between 1 and 65535, got %d", p.Port)
	}
	return nil
}

func (p *SelfMetricsPolicy) Evaluate(ctx context.Context) (*confmap.Conf, error) {
	collectorID := ctx.Value(contextKeyCollectorID)
	if collectorID == nil || collectorID == "" {
		return nil, ErrNoCollectorID
	}
	fleetID := ctx.Value(contextKeyFleetID)
	if fleetID == nil || fleetID == "" {
		return nil, ErrNoFleetID
	}

	attrs := []config.AttributeNameValue{
		{
			Name:  "service.instance.id",
			Value: collectorID,
		},
		{
			Name:  "gcp.fleet_id",
			Value: fleetID,
		},
	}
	if v := ctx.Value(googlepolicy.ContextKeyProjectID); v != nil && v != "" {
		attrs = append(attrs, config.AttributeNameValue{
			Name:  "gcp.project_id",
			Value: v,
		})
	}

	conf := &otelcol.Config{}

	// With the telemetry.inProcessReader feature gate enabled, internal
	// metrics and logs are handed to the self-observability pipelines in
	// memory by the selftelemetry receiver instead of being pushed over OTLP
	// to this policy's loopback receiver, so no local port is opened.
	inProcess := inProcessReaderEnabled()

	endpoint := fmt.Sprintf("http://localhost:%d", p.Port)
	protocol := "grpc"
	insecure := true
	// Export self metrics once a minute. Every collector in a fleet reports
	// these, so the interval sets the volume stored and queried per collector.
	interval := 60000
	timeout := 30000
	// Start from the telemetry factory's default config and override only what
	// this policy actually cares about. Building otelconftelemetry.Config as a
	// literal silently drops every default the factory supplies -- most
	// importantly Logs.Encoding, whose zero value makes the collector fail at
	// startup with "failed to create logger: no encoder name specified", but
	// also log sampling and the stderr output paths.
	telemetryCfg := otelconftelemetry.NewFactory().CreateDefaultConfig().(*otelconftelemetry.Config)

	telemetryCfg.Resource = otelconftelemetry.ResourceConfig{
		Resource: config.Resource{
			Attributes: attrs,
		},
	}

	telemetryCfg.Logs.Level = zapcore.InfoLevel
	if inProcess {
		// The inprocesstelemetry factory tees the logger into an in-memory
		// buffer that the selftelemetry receiver drains, so no log processor
		// (and no OTLP export to a local port) is configured here.
		telemetryCfg.Logs.Processors = []config.LogRecordProcessor{}
	} else {
		telemetryCfg.Logs.Processors = []config.LogRecordProcessor{
			{
				Batch: &config.BatchLogRecordProcessor{
					Exporter: config.LogRecordExporter{
						OTLP: &config.OTLP{
							Endpoint: &endpoint,
							Protocol: &protocol,
							Insecure: &insecure,
						},
					},
				},
			},
		}
	}

	telemetryCfg.Metrics.Level = configtelemetry.LevelNormal
	if inProcess {
		// The selftelemetry receiver below reads internal metrics from the
		// in-memory reader that the inprocesstelemetry factory attaches to the
		// internal MeterProvider, so no reader (and no host endpoint) is
		// configured here. The explicit empty slice also replaces the factory's
		// default Prometheus pull reader on :8888.
		telemetryCfg.Metrics.MeterProvider = config.MeterProvider{
			Readers: []config.MetricReader{},
		}
	} else {
		// Replaces the factory's default Prometheus pull reader on :8888, which
		// this collector does not expose.
		telemetryCfg.Metrics.MeterProvider = config.MeterProvider{
			Readers: []config.MetricReader{
				{
					Periodic: &config.PeriodicMetricReader{
						Interval: &interval,
						Timeout:  &timeout,
						Exporter: config.PushMetricExporter{
							OTLP: &config.OTLPMetric{
								Endpoint: &endpoint,
								Protocol: &protocol,
								Insecure: &insecure,
							},
						},
					},
				},
			},
		}
	}

	conf.Service = service.Config{
		Telemetry: telemetryCfg,
	}

	// The control plane extension reports policy set state on the collector's
	// internal MeterProvider, which reaches the self-metrics pipeline either
	// through the selftelemetry receiver (in-process) or through the periodic
	// reader configured above pushing into this policy's own OTLP receiver.
	// It is enabled here rather than in
	// the distribution's static config because it only reports anything
	// meaningful when the control plane provider is driving the collector,
	// which is exactly when this policy is evaluated.
	//
	// Configured as a raw map for the same reason resourcedetection and
	// transform below are: it keeps the provider from taking a module
	// dependency on the extension. The extension's Config is intentionally
	// empty, since policy set identity is derived from the active policy set
	// rather than configured.
	//
	// The ID is deliberately unnamed, unlike googleclientauth/<policy> in the
	// destination policy. The extension reads process wide state, has no
	// per-policy config and is not referenced by ID from any pipeline, so a
	// single googlecontrolplane instance per collector is the right shape, the
	// same way the googlepolicy processor is registered.
	cpExtType, _ := component.NewType("googlecontrolplane")
	cpExtID := component.NewID(cpExtType)

	conf.Extensions = map[component.ID]component.Config{
		cpExtID: component.Config(map[string]any{}),
	}

	// Declaring the extension above only defines it; the collector instantiates
	// nothing that is not also listed under service::extensions.
	conf.Service.Extensions = extensions.Config{cpExtID}

	if inProcess {
		// No OTLP receiver, and therefore no listening port. The selftelemetry
		// receivers are configured as raw maps, like resourcedetection and
		// transform, so the provider does not take a module dependency on the
		// receiver. Metrics and logs use separate receiver instances because
		// they want different collection intervals: metrics are collected once
		// a minute, like the loopback reader, while logs are drained every few
		// seconds so remote diagnostics stay timely and the bounded in-memory
		// log buffer does not overflow between drains.
		conf.Receivers = map[component.ID]component.Config{
			selfTelemetryReceiverID(p.Name, pipeline.SignalMetrics): component.Config(map[string]any{
				"collection_interval": time.Duration(interval) * time.Millisecond,
				"timeout":             time.Duration(timeout) * time.Millisecond,
			}),
			selfTelemetryReceiverID(p.Name, pipeline.SignalLogs): component.Config(map[string]any{
				"collection_interval": selfLogsCollectionInterval,
				"timeout":             time.Duration(timeout) * time.Millisecond,
			}),
		}
	} else {
		otlpReceiver := otlpreceiver.NewFactory().CreateDefaultConfig().(*otlpreceiver.Config)
		otlpReceiver.Protocols.HTTP = configoptional.None[otlpreceiver.HTTPConfig]()
		grpcConfig := otlpReceiver.Protocols.GRPC.GetOrInsertDefault()
		grpcConfig.NetAddr.Endpoint = fmt.Sprintf("localhost:%d", p.Port)

		otlpReceiverType, _ := component.NewType("otlp")
		otlpReceiverID := component.NewIDWithName(otlpReceiverType, p.Name)

		conf.Receivers = map[component.ID]component.Config{
			otlpReceiverID: component.Config(otlpReceiver),
		}
	}

	rdType, _ := component.NewType("resource_detection")
	rdID := component.NewIDWithName(rdType, p.Name)
	rdCfg := googlepolicy.SelfResourceDetectionProcessorConfig()

	transformType, _ := component.NewType("transform")
	transformID := component.NewIDWithName(transformType, p.Name)
	// Resource statements run after resourcedetection (override: false), so
	// values detected for the host win. Off Google Cloud the gcp detector
	// reports nothing; the region the collector resolved for its control plane
	// subscription then serves as the cloud.region fallback that
	// telemetry.googleapis.com requires. It is applied here rather than in
	// service::telemetry::resource, where it would already be present when
	// resourcedetection runs and would shadow the host's detected region.
	resourceStatements := []string{
		`set(resource.attributes["gcp.project_id"], resource.attributes["cloud.account.id"]) where resource.attributes["gcp.project_id"] == nil and resource.attributes["cloud.account.id"] != nil`,
	}
	if region, _ := ctx.Value(contextKeyRegion).(string); region != "" {
		resourceStatements = append(resourceStatements, googlepolicy.CloudRegionFallbackStatement(region))
	}
	// OpenTelemetry Go SDK providers merge OTEL_RESOURCE_ATTRIBUTES onto the
	// collector's internal telemetry resource via resource.Environment(). Strip
	// gcp.telemetry_type so log-routing values set via OTEL_RESOURCE_ATTRIBUTES
	// do not divert collector self-logs or cause telemetry.googleapis.com to
	// reject collector self-metrics.
	resourceStatements = append(resourceStatements, googlepolicy.DeleteTelemetryTypeStatement)
	transformCfg := map[string]any{
		"error_mode": "ignore",
		"log_statements": []map[string]any{
			{
				"context":    "resource",
				"statements": resourceStatements,
			},
		},
		"metric_statements": []map[string]any{
			{
				"context":    "resource",
				"statements": resourceStatements,
			},
			// Cloud Monitoring's OTLP ingestion (telemetry.googleapis.com) maps
			// metrics onto the prometheus_target Monitored Resource using only
			// standard target keys (instance, job, location, cluster, namespace)
			// and drops other OTLP resource attributes from individual metric
			// time series (retaining them only on target_info/gauge). Promoting
			// gcp.fleet_id, service.instance.id, and service.version onto each
			// datapoint preserves them as directly queryable metric labels on
			// gcp.policy.set.active/gauge and all other collector self-metrics.
			// Note that service.instance.id is promoted even though ingestion
			// also maps it to prometheus_target.instance, because the Management
			// Plane keys on the service_instance_id metric label as the collector
			// ID.
			//
			// The `where ... != nil` guards are load-bearing: on ottl >= v0.162.0,
			// set() writes an empty value (ValueTypeEmpty) when the source resolves
			// to nil rather than skipping, which would stamp e.g. service.version=""
			// on every datapoint when the resource attribute is absent.
			{
				"context": "datapoint",
				"statements": []string{
					`set(datapoint.attributes["gcp.fleet_id"], resource.attributes["gcp.fleet_id"]) where resource.attributes["gcp.fleet_id"] != nil`,
					`set(datapoint.attributes["service.instance.id"], resource.attributes["service.instance.id"]) where resource.attributes["service.instance.id"] != nil`,
					`set(datapoint.attributes["service.version"], resource.attributes["service.version"]) where resource.attributes["service.version"] != nil`,
				},
			},
		},
	}

	filterType, _ := component.NewType("filter")
	filterID := component.NewIDWithName(filterType, p.Name)
	filterCfg := map[string]any{
		"error_mode":        "ignore",
		"metric_conditions": []string{selfMetricsAllowlistCondition()},
	}

	conf.Processors = map[component.ID]component.Config{
		rdID:        component.Config(rdCfg),
		transformID: component.Config(transformCfg),
		filterID:    component.Config(filterCfg),
	}

	cm := confmap.New()
	if err := cm.Marshal(conf); err != nil {
		return nil, fmt.Errorf("policy implementation failure for %s: marshaling config got error '%w'", p.PolicyName(), err)
	}

	return cm, nil
}

func (p *SelfMetricsPolicy) LogsPipelines(preExportProcessors []component.ID, exporters []component.ID, _ []component.ID) (*confmap.Conf, error) {
	return p.createPipeline(pipeline.SignalLogs, preExportProcessors, exporters)
}

func (p *SelfMetricsPolicy) MetricsPipelines(preExportProcessors []component.ID, exporters []component.ID, _ []component.ID) (*confmap.Conf, error) {
	return p.createPipeline(pipeline.SignalMetrics, preExportProcessors, exporters)
}

func (p *SelfMetricsPolicy) TracesPipelines(_ []component.ID, _ []component.ID, _ []component.ID) (*confmap.Conf, error) {
	return nil, nil
}

func (p *SelfMetricsPolicy) createPipeline(signal pipeline.Signal, preExportProcessors []component.ID, exporters []component.ID) (*confmap.Conf, error) {
	otlpReceiverType, _ := component.NewType("otlp")
	otlpReceiverID := component.NewIDWithName(otlpReceiverType, p.Name)

	receiverID := otlpReceiverID
	if inProcessReaderEnabled() {
		receiverID = selfTelemetryReceiverID(p.Name, signal)
	}

	rdType, _ := component.NewType("resource_detection")
	rdID := component.NewIDWithName(rdType, p.Name)

	transformType, _ := component.NewType("transform")
	transformID := component.NewIDWithName(transformType, p.Name)

	processors := []component.ID{rdID, transformID}
	if signal == pipeline.SignalMetrics {
		filterType, _ := component.NewType("filter")
		filterID := component.NewIDWithName(filterType, p.Name)
		processors = append(processors, filterID)
	}
	processors = append(processors, preExportProcessors...)

	pipeID := pipeline.NewIDWithName(signal, p.Name)
	conf := &otelcol.Config{
		Service: service.Config{
			Pipelines: pipelines.Config{
				pipeID: &pipelines.PipelineConfig{
					Receivers:  []component.ID{receiverID},
					Processors: processors,
					Exporters:  exporters,
				},
			},
		},
	}
	cm := confmap.New()
	if err := cm.Marshal(conf); err != nil {
		return nil, fmt.Errorf("policy implementation failure for %s: marshaling %s pipeline got error '%w'", p.PolicyName(), signal, err)
	}
	return cm, nil
}

func (p *SelfMetricsPolicy) ContextSetup(ctx context.Context, collectorID, fleetID string) context.Context {
	ctx = context.WithValue(ctx, contextKeyCollectorID, collectorID)
	ctx = context.WithValue(ctx, contextKeyFleetID, fleetID)
	return ctx
}

// inProcessReaderFeatureGateID is the ID of the feature gate registered by
// the inprocesstelemetry telemetry factory
// (components/google-built-opentelemetry-collector/telemetry/inprocesstelemetry).
// It is duplicated rather than imported so the provider does not take a module
// dependency on the telemetry factory.
const inProcessReaderFeatureGateID = "telemetry.inProcessReader"

// inProcessReaderEnabled reports whether the telemetry.inProcessReader feature
// gate is registered and enabled. The gate is only registered when the binary
// is built with the inprocesstelemetry factory; if it is absent (or disabled),
// the policy keeps using the OTLP loopback for internal metrics, because the
// selftelemetry receiver would have no in-memory reader to collect from.
//
// It is a variable so tests can override it.
var inProcessReaderEnabled = func() bool {
	enabled := false
	featuregate.GlobalRegistry().VisitAll(func(g *featuregate.Gate) {
		if g.ID() == inProcessReaderFeatureGateID {
			enabled = g.IsEnabled()
		}
	})
	return enabled
}

// selfLogsCollectionInterval is how often the selftelemetry receiver drains
// the in-process log buffer into the self-logs pipeline. The OTLP batch log
// processor it replaces exported about once a second; a few seconds keeps
// self-logs timely while staying well within the buffer's capacity.
const selfLogsCollectionInterval = 5 * time.Second

// selfTelemetryReceiverID returns the ID of the selftelemetry receiver that
// feeds internal telemetry of the given signal in-process into the policy's
// pipeline for that signal, e.g. selftelemetry/default_self_metrics_logs.
func selfTelemetryReceiverID(policyName string, signal pipeline.Signal) component.ID {
	selfTelemetryType, _ := component.NewType("selftelemetry")
	return component.NewIDWithName(selfTelemetryType, policyName+"_"+signal.String())
}

// allowedSelfMetricNames is the curated allowlist of collector
// self-observability metrics permitted through the built-in self-metrics
// pipeline. Every other metric produced by the collector SDK or components
// (such as per-processor item counters, in-flight request gauges, and Go
// runtime stats) is dropped before export.
var allowedSelfMetricNames = []string{
	// Collector process health
	"otelcol_process_cpu_seconds",
	"otelcol_process_memory_rss",
	"otelcol_process_uptime",

	// Receiver boundary efficacy
	"otelcol_receiver_accepted_log_records",
	"otelcol_receiver_accepted_metric_points",
	"otelcol_receiver_accepted_spans",
	"otelcol_receiver_failed_log_records",
	"otelcol_receiver_failed_metric_points",
	"otelcol_receiver_failed_spans",
	"otelcol_receiver_refused_log_records",
	"otelcol_receiver_refused_metric_points",
	"otelcol_receiver_refused_spans",

	// Exporter boundary efficacy
	"otelcol_exporter_send_failed_log_records",
	"otelcol_exporter_send_failed_metric_points",
	"otelcol_exporter_send_failed_spans",
	"otelcol_exporter_sent_log_records",
	"otelcol_exporter_sent_metric_points",
	"otelcol_exporter_sent_spans",

	// Exporter queue saturation and drop visibility
	"otelcol_exporter_enqueue_failed_log_records",
	"otelcol_exporter_enqueue_failed_metric_points",
	"otelcol_exporter_enqueue_failed_spans",
	"otelcol_exporter_queue_capacity",
	"otelcol_exporter_queue_size",

	// Queue batch processor saturation and drop visibility
	"otelcol_processor_queuebatch_enqueue_failed_items",
	"otelcol_processor_queuebatch_queue_capacity",
	"otelcol_processor_queuebatch_queue_size",

	// Active control-plane policy set status
	"gcp.policy.set.active",

	// xDS control-plane client health (gRFC A78)
	"grpc.xds_client.connected",
	"grpc.xds_client.resource_updates_invalid",
	"grpc.xds_client.resource_updates_valid",
	"grpc.xds_client.resources",
	"grpc.xds_client.server_failure",
}

// AllowedSelfMetricNames returns a copy of the curated self-observability
// metric allowlist permitted through the built-in self-metrics pipeline.
func AllowedSelfMetricNames() []string {
	return slices.Clone(allowedSelfMetricNames)
}

// selfMetricsAllowlistCondition returns the OTTL metric filter condition that
// drops every metric whose name is not in allowedSelfMetricNames.
func selfMetricsAllowlistCondition() string {
	escaped := make([]string, len(allowedSelfMetricNames))
	for i, name := range allowedSelfMetricNames {
		escaped[i] = regexp.QuoteMeta(name)
	}
	// Use \A...\z rather than ^...$ so the condition contains no literal "$",
	// avoiding confmap dollar-sign escaping while matching the full metric name.
	pattern := `\A(?:` + strings.Join(escaped, "|") + `)\z`
	return fmt.Sprintf("not IsMatch(metric.name, %s)", strconv.Quote(pattern))
}
