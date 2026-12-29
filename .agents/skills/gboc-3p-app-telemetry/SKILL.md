---
name: gboc-3p-app-telemetry
description: >-
  Configures the Google-Built OpenTelemetry Collector (GBOC, otelcol-google) on
  a Compute Engine VM to collect a third-party application's logs and metrics
  in the same shape as the Ops Agent, and validates the result against an Ops
  Agent baseline. Use when asked to migrate, reproduce or compare Ops Agent
  third-party app telemetry with GBOC, for example nginx, postgresql, redis,
  couchdb, memcached, apache, mysql, mongodb, elasticsearch, rabbitmq, vault,
  cassandra, tomcat or another JMX application. Don't use for log formats the
  Ops Agent has no parser for, or for Kubernetes deployments.
---

# GBOC third-party app telemetry (Ops Agent parity)

The Ops Agent ships built-in log parsers and metrics receivers for third-party
apps. GBOC does not ship the parsers, and which metrics receivers it has depends
on the build. This skill reproduces the Ops Agent's output with GBOC components
and then checks the result against an Ops Agent baseline:

-   **Logs:** `filelog` receiver + `transform` processor + `googlecloud`
    exporter, translated from the Ops Agent source.
-   **Metrics:** the app's native receiver where the build has one. For JMX
    apps, the standalone OpenTelemetry JMX Metric Scraper pushing OTLP to GBOC.
-   **Validation:** baseline, controlled cutover, comparison and restoration on
    one test VM.

## Ground rules

1.  **No service changes without the user's go-ahead.** Reading state and
    validating configs is fine. Stopping the Ops Agent, starting the collector,
    restarting anything, or changing file permissions or group membership needs
    an explicit yes. Show the exact commands first.
2.  **Check the build; don't assume.** Support differs between collector
    builds. Run `otelcol-google components` and `otelcol-google validate`
    against the binary that will actually run, and read
    [compatibility-and-limitations.md](references/compatibility-and-limitations.md).
3.  **Config validation is not ingestion.** A passing `validate` shows the
    config loads. Only a live comparison against an Ops Agent baseline shows
    parity. Report the two separately.
4.  **Keep credentials out of configs, chat and commits.** Configs read them
    with `${env:NAME}` from a root-only environment file. Never print or commit
    that file, raw log entries, or project and instance identifiers.
5.  **Don't change collection behaviour silently.** The configs in `examples/`
    read logs from the end of the file and keep no checkpoint; the configs in
    `samples/` read from the start and keep a checkpoint with `file_storage`.
    Each is what was tested for those apps. If the user needs something else
    (a different checkpoint setting, a different interval, extra paths), say
    what changes and what is untested, and let them decide.
6.  **Report what was observed.** Keep observations apart from assumptions, and
    leave untested cases marked untested.

## Workflow

### 1. Gather the facts

Ask for, or read from the VM:

-   The app, its version, and which log streams and metrics the Ops Agent
    collects today (`/etc/google-cloud-ops-agent/config.yaml`): include paths,
    collection interval, endpoints, and any non-default settings.
-   Whether an Ops Agent baseline exists in Cloud Logging and Cloud Monitoring.
    Parity can only be shown against a baseline.
-   The collector binary that will run and how it was built.
-   Whether the collector's service user can read the app's log files. The Ops
    Agent reads them as root; `otelcol-google` usually cannot until access is
    granted.

### 2. Check what the collector build supports

```bash
otelcol-google --version
otelcol-google components     # receivers, processors, exporters in this build
```

The component list uses the names `file_log` and `resource_detection`; the
spellings `filelog` and `resourcedetection` used in the examples were accepted
by both builds that were checked. If the app's native metrics receiver is
missing from the build, say so and stop: do not substitute another receiver or
claim support. JMX apps do not need a receiver; see step 4.

### 3. Build the logs pipeline

Start from an example in [examples/](examples/) or a sample in
[samples/](samples/README.md) if the app has one, and change only its
parameters or the lines marked `CHANGE ME`. Otherwise:

1.  Find the app and its receiver types in
    [ops-agent-references.md](references/ops-agent-references.md). If the app
    has no Ops Agent logging parser, this skill does not apply; treat the log
    as a custom format using the
    [filelog receiver documentation](https://github.com/open-telemetry/opentelemetry-collector-contrib/tree/main/receiver/filelogreceiver).
2.  Fetch `apps/<app>.go` (and the OTel golden, if one exists) from the
    ops-agent repository with `curl`, as that reference describes.
3.  Translate it with the rules in
    [ops-agent-to-gboc-mapping.md](references/ops-agent-to-gboc-mapping.md):
    regex flavour, timestamp, type casts, severity, `httpRequest`, log name,
    multiline handling. Do not copy the goldens verbatim: they use OTTL
    functions that GBOC does not have.
4.  To match the Ops Agent's labels, empty fields, unparsed lines and
    whitespace as well, apply
    [parity-rules.md](references/parity-rules.md). The configs in `samples/`
    follow those rules.

### 4. Build the metrics pipeline

-   **Native receiver:** configure it with the Ops Agent's interval (60 s by
    default) and endpoint. Compare its default metric set with the Ops Agent's
    list for the app, and disable any metric the Ops Agent does not report
    (as [memcached.yaml](examples/memcached.yaml) does).
-   **JMX apps** (Cassandra, Tomcat and others the Ops Agent collects over
    JMX): follow [jmx-metrics.md](references/jmx-metrics.md).

### 5. Parameterise and validate the config

-   Put paths, endpoints and credentials behind `${env:NAME:-default}` or, for
    credentials, `${env:NAME}` with no default so a missing value fails
    validation instead of starting half-configured. See
    [collector.env.example](examples/collector.env.example).
-   Validate with the target binary, as the collector's user:

    ```bash
    sudo -u otelcol-google /usr/bin/otelcol-google validate --config=/etc/otelcol-google/app.yaml
    ```

### 6. Deploy and compare on a test VM

Follow [deploy-and-validate.md](references/deploy-and-validate.md). In outline:

1.  Check the prerequisites, including log read access for `otelcol-google`.
2.  Stage the config as a new file and validate it.
3.  Record the starting state and save an Ops Agent baseline (logs and
    metrics) for the app.
4.  With the user's go-ahead: stop the Ops Agent, point the collector unit at
    the config with a systemd drop-in, start the collector. Start, don't
    enable.
5.  After four collection intervals, compare with the baseline: metric types,
    kinds, value types, labels, resource, instrumentation labels, point
    spacing and values; log names, payload fields and types, severity,
    `httpRequest`, labels; loss and duplication.
6.  Restore the Ops Agent, or leave GBOC running, as the user decides.

### 7. Report

Give a comparison table (`Telemetry | Item | Ops Agent baseline | GBOC |
Status`), the documented differences, and what was not tested. Samples taken
under the two agents are from different times: say "comparable", not "equal",
for changing values.

## Files in this skill

| Path | Purpose |
| --- | --- |
| [references/ops-agent-references.md](references/ops-agent-references.md) | Where each app's Ops Agent parser lives, and how to fetch it. |
| [references/ops-agent-to-gboc-mapping.md](references/ops-agent-to-gboc-mapping.md) | Rules for translating an Ops Agent parser into GBOC components, with a worked Nginx example. |
| [references/parity-rules.md](references/parity-rules.md) | What a config needs beyond the mapping so that log entries and metrics match the Ops Agent's: labels, empty fields, unparsed lines, whitespace, multiline, metric scope. |
| [references/jmx-metrics.md](references/jmx-metrics.md) | JMX Metric Scraper → OTLP → GBOC: pinned install, setup, security, observed behaviour. |
| [references/deploy-and-validate.md](references/deploy-and-validate.md) | Prerequisites, staging, controlled cutover, what to compare, restoration, and the query commands. |
| [references/compatibility-and-limitations.md](references/compatibility-and-limitations.md) | Which build each example needs, what was tested and how, known differences, restart and checkpoint limits, untested cases. |
| [examples/](examples/) | Configs for Nginx, PostgreSQL, Redis, CouchDB, Memcached and Cassandra, a JMX scraper unit and environment file, and an environment-file template. |
| [samples/](samples/README.md) | One folder per app, with configs for Apache, Elasticsearch, MongoDB, MySQL, RabbitMQ, Tomcat (with its JMX scraper unit and environment file) and Vault, and the comparison results for each. |

## Key gotchas

-   **Regex flavour:** Ops Agent regexes use Ruby `(?<name>...)`. Write
    `(?P<name>...)` for the `regex_parser` operator and OTTL.
-   **`jsonPayload` vs. labels:** the exporter turns the log record body (a map)
    into `jsonPayload` and attributes into labels, except the special `gcp.*`
    attributes. Put user-facing fields in the body.
-   **`httpRequest`:** build the `attributes["gcp.http_request"]` map. Cast
    `status` to an integer; keep `responseSize` a string.
-   **Placeholder values:** apache/nginx-style parsers omit fields equal to `-`.
-   **Labels differ:** entries from the `examples/` configs carry
    `log.file.name`, and lack the Ops Agent's
    `compute.googleapis.com/resource_name`; their native receivers report
    their own `instrumentation_source` and version. The `samples/` configs set
    the Ops Agent's labels and scope instead; see
    [parity-rules.md](references/parity-rules.md).
-   **Operator availability:** an operator or receiver may be missing from a
    given build. `otelcol-google validate` names the unknown component.
-   **Cumulative metrics restart at cutover:** start times reset when the
    collector (or the JMX scraper) starts.

## Status

This skill packages work that predates it. The example configs were written by
hand during manual Ops Agent parity tests on a single test VM. No agent runtime
loaded or executed a skill in those tests, and none of the packaged examples
has had a live ingestion test since they were parameterised (only config
validation, workstation sample checks, and a local file-exporter
receiver-output check of the Redis and PostgreSQL metric blocks). Details are
in [compatibility-and-limitations.md](references/compatibility-and-limitations.md).

The configs in `samples/` were each compared with an Ops Agent baseline on a
test VM; the results and their limits are in
[samples/README.md](samples/README.md).
