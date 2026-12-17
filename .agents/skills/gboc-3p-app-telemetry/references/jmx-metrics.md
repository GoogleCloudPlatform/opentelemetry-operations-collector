# JMX application metrics: JMX Metric Scraper → OTLP → GBOC

The Ops Agent collects Cassandra, JVM and other Java application metrics over
JMX. The GBOC builds checked for this skill have no `jmx` receiver (see
[compatibility-and-limitations.md](compatibility-and-limitations.md)). The
approach here runs the standalone
[OpenTelemetry JMX Metric Scraper](https://github.com/open-telemetry/opentelemetry-java-contrib/tree/main/jmx-scraper)
next to the application and pushes its metrics over OTLP gRPC to a loopback
receiver in GBOC:

```text
application JVM --JMX--> opentelemetry-jmx-scraper.jar --OTLP gRPC (loopback)--> otelcol-google --> Cloud Monitoring
```

Two target systems were validated, both with the `legacy` definitions:
Cassandra with JVM metrics (`cassandra,jvm`), which the setup below walks
through, and Tomcat with JVM metrics (`tomcat,jvm`), described under
"Observed in the Tomcat validation". Treat any other target system as untested
until you have compared it with an Ops Agent baseline.

## Prerequisites

In addition to those in [deploy-and-validate.md](deploy-and-validate.md):

-   A collector build with the `otlp` receiver, the `metric_start_time`,
    `resourcedetection` and `transform` processors and the `googlecloud`
    exporter. Confirm with `otelcol-google validate` on
    [cassandra-jmx.yaml](../examples/cassandra-jmx.yaml).
-   A Java runtime on the VM. JRE 11 was validated; the scraper printed an
    "illegal reflective access" warning at startup, which did not affect
    collection.
-   JMX reachable from the VM itself. Cassandra listens on `127.0.0.1:7199` by
    default. Prefer loopback-only JMX.
-   About 100 MiB of memory for the scraper (98 MiB resident in a dry run).

## Setup

Nothing below starts or stops a service until step 5. Installing the jar and
the staged files changes the VM's file system; get the user's go-ahead.

### 1. Install the pinned scraper jar

Use a pinned release, never `latest`, and install only if the checksum matches:

```bash
VERSION=v1.63.0
SHA256=99c61b1f4ac58c918b0042e761356e7040a675b4cee920cccf3fa9e763ce0369
curl -fsSL -o /tmp/opentelemetry-jmx-scraper.jar \
  "https://github.com/open-telemetry/opentelemetry-java-contrib/releases/download/${VERSION}/opentelemetry-jmx-scraper.jar"
echo "${SHA256}  /tmp/opentelemetry-jmx-scraper.jar" | sha256sum -c - \
  && sudo install -d -o root -g root -m 0755 /opt/otel \
  && sudo install -o root -g root -m 0644 /tmp/opentelemetry-jmx-scraper.jar /opt/otel/opentelemetry-jmx-scraper.jar \
  || echo "checksum mismatch or install failure: do not continue"
```

The checksum above equals the digest GitHub publishes for that release asset
(checked 2026-12-10). The release's `.asc` signature was not verified. To use
another release, change the version and checksum together, taking the checksum
from the release page, and re-validate.

### 2. Test the JMX connection

Run as the collector's service user, on the VM:

```bash
sudo -u otelcol-google env \
  OTEL_JMX_SERVICE_URL=service:jmx:rmi:///jndi/rmi://127.0.0.1:7199/jmxrmi \
  OTEL_JMX_TARGET_SYSTEM=cassandra,jvm OTEL_JMX_TARGET_SOURCE=legacy \
  OTEL_METRICS_EXPORTER=logging OTEL_TRACES_EXPORTER=none OTEL_LOGS_EXPORTER=none \
  java -jar /opt/otel/opentelemetry-jmx-scraper.jar -test
```

Expected: `JMX connection test OK` and exit code 0.

### 3. Optional dry run (exports nothing)

The same command without `-test`, plus `OTEL_METRIC_EXPORT_INTERVAL=60000`,
wrapped in `timeout 225`, prints three collection cycles to the terminal while
the Ops Agent keeps running. Compare metric names, labels and value types with
the Ops Agent baseline before any cutover. For Cassandra this showed all 32
baseline metric types with matching labels and kinds, and no value-type
conversion was needed.

### 4. Stage the collector config, environment file and unit

| File | Install as | Owner, mode |
| --- | --- | --- |
| [cassandra-jmx.yaml](../examples/cassandra-jmx.yaml) | a new file under `/etc/otelcol-google/` (do not overwrite `config.yaml`) | `root:root`, 0644 |
| [jmx-scraper-cassandra.env](../examples/jmx-scraper/jmx-scraper-cassandra.env) | `/etc/otel/jmx-scraper-cassandra.env` | `root:root`, 0600 |
| [otel-jmx-scraper-cassandra.service](../examples/jmx-scraper/otel-jmx-scraper-cassandra.service) | `/etc/systemd/system/otel-jmx-scraper-cassandra.service`, then `systemctl daemon-reload` | `root:root`, 0644 |

What the collector config adds for metrics:

-   **`otlp/cassandra_jmx`** on `127.0.0.1:4317`. Keep it on loopback: the
    receiver is unauthenticated, so any local process can push metrics.
-   **`transform/cassandra_metrics`** sets the scope to
    `agent.googleapis.com/cassandra`, version `1.0`. The Ops Agent baseline
    reported both `cassandra.*` and `jvm.*` under that scope, so the
    `instrumentation_source` and `instrumentation_version` labels match.
-   **`googlecloud` metric settings:** `prefix: workload.googleapis.com`,
    `service_resource_labels: false` (drops the Java SDK's
    `service.name=unknown_service:java`), `instrumentation_library_labels: true`
    and `skip_create_descriptor: true`. This was validated only in a project
    where the Ops Agent had already written these metric types.
-   **`metric_start_time`** with `subtract_initial_point`. See "Known
    behaviour" below for what it did not prevent.

The unit runs the scraper as the collector's user with network access limited
to loopback, no capabilities and a read-only file system. Check the paths
listed in its header, then `systemd-analyze verify` the installed unit. Do not
add `MemoryDenyWriteExecute`: it breaks the JVM's JIT compiler.

### 5. Cutover and verification (changes the VM)

Follow [deploy-and-validate.md](deploy-and-validate.md), with these additions.

Before the cutover (read-only): the application's JMX port must be listening
and the OTLP port must be free.

```bash
sudo ss -ltn | grep -E ':(7199|4317)\s'      # expect 7199 only
```

After the collector has started and reports "Everything is ready":

```bash
sudo ss -ltn | grep -E ':4317\s'                                   # the collector's loopback OTLP port
sudo systemctl start otel-jmx-scraper-cassandra                    # start only; do not enable
sudo journalctl -u otel-jmx-scraper-cassandra --since -1min --no-pager | grep 'JMX scraping started'
```

If the scraper does not log `JMX scraping started`, stop it and follow the
restoration step. For restoration, stop the scraper before the collector.

## Observed in the Cassandra validation

Cassandra 4.0 on Java 11, PR #659 collector build (0.160.0), scraper v1.63.0.

| Item | Observed |
| --- | --- |
| Metric types | 32 (16 `cassandra.*`, 16 `jvm.*`), 72 time series; none missing, none extra |
| Interval | 60 s |
| Kinds and value types | 6 CUMULATIVE/INT64, 9 GAUGE/DOUBLE, 17 GAUGE/INT64; same as the Ops Agent for every type |
| Labels, resource, instrumentation labels | Same as the Ops Agent |
| Scraper restart | Recovered in about 2 s; one collection cycle missed (103 s between points) |
| Collector restart with the scraper running | Scraper reconnected; no cycle missed in that run |

Values were sampled at different times under the two agents, so they are
comparable, not equal.

## Observed in the Tomcat validation

Tomcat 10.1.60 on OpenJDK 17 (Debian 12), PR #659 collector build (0.160.0).
The files are in [../samples/tomcat/](../samples/tomcat/):
`tomcat-gboc-config.yaml`, `jmx-scraper-tomcat.env` and
`otel-jmx-scraper-tomcat.service`. Tomcat's JMX port in that setup is 8050.

| Item | Observed |
| --- | --- |
| Metric types | 23 (7 `tomcat.*`, 16 `jvm.*`); none missing, none extra |
| Kinds, value types, labels | Same as the Ops Agent for all 23, with the `tomcat.sessions` change below |
| `tomcat.sessions` | The scraper reports one INT64 value per web app, with a `context` label. The Ops Agent reports one DOUBLE value without labels. Casting the value alone leaves the `context` label (22 of 23 types matched). The sample sums across `context` and converts the type with `metrics_transform` (`aggregate_labels`, then `toggle_scalar_data_type`) |
| Scraper versions | 1.62.1-alpha in the full logs and metrics comparison (settings in a properties file); 1.63.0-alpha in a metrics-only check with the 0600 environment file, loopback JMX and the hardened unit |
| Unit hardening | `systemd-analyze security` exposure 8.3 with four basic directives, 2.9 with the directives in the sample unit; all 23 metric types still arrived |

The combined setup in `samples/tomcat/` (logs, environment file and hardened
unit together) has not been re-run end to end in its packaged form.

## Known behaviour

-   **Rate spike when the scraper starts.** After the cutover and after a
    scraper restart, Cloud Monitoring's per-minute delta for counters jumped to
    roughly the counter's lifetime total (for
    `cassandra.compaction.tasks.completed`: 312,722 and 563,481 in the two
    minutes after a restart, against a normal 40). The cumulative start time
    moved to the scraper's start while the raw counter value carried on.
    `metric_start_time` with `subtract_initial_point` did not prevent this. The
    explanation (the new start time being treated as a counter reset) is an
    interpretation of the data, not confirmed against documentation. The Ops
    Agent's own first points showed the same pattern on a smaller scale. To
    measure it, query the counter with `aggregation.alignmentPeriod=60s` and
    `aggregation.perSeriesAligner=ALIGN_DELTA` around the restart.
-   **Descriptor units.** The units of seven `cassandra.*` metric descriptors
    changed at cutover. Compare the descriptors before and after.
-   **One scraper per application.** With several JMX applications on one VM,
    run one scraper unit per application, each pushing to its own loopback OTLP
    port and pipeline, so each pipeline can set its own scope. This layout was
    not tested.

## Not tested (JMX-specific)

General limits (restarts, reboots, outages) are in
[compatibility-and-limitations.md](compatibility-and-limitations.md). Specific
to this path:

-   JMX authentication or TLS (`OTEL_JMX_USERNAME` / `OTEL_JMX_PASSWORD`).
-   Target systems other than `cassandra,jvm` and `tomcat,jvm`, and
    definitions other than `legacy`.
-   Scraper export retry while the collector is down.
-   Non-zero latency and error counters (the test node was idle).
-   A project where the metric descriptors do not already exist.
