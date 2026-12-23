# Parity rules: what a GBOC config needs to match the Ops Agent

[ops-agent-to-gboc-mapping.md](ops-agent-to-gboc-mapping.md) explains how to
translate an Ops Agent log processor into stock GBOC components. Configs built
from those rules alone were validated against the Ops Agent for six apps. They
parsed most lines, but no entry was identical to the Ops Agent's, and some
entries were not parsed. The rules below close those gaps. The six checkpointed
samples in `../samples/` (`apache`, `elasticsearch`, `mongodb`, `mysql`,
`rabbitmq` and `tomcat`) follow them.

## Logs

1.  **Labels.** The Ops Agent adds two labels to every entry and no file name.
    -   Set `include_file_name: false` on the receiver. Otherwise every entry
        gets a `log.file.name` label.
    -   Add the labels in the `transform` processor, for every entry, parsed or
        not:

        ```yaml
        - set(attributes["logging.googleapis.com/instrumentation_source"], "agent.googleapis.com/<receiver type>")
        - set(attributes["compute.googleapis.com/resource_name"], resource.attributes["host.name"]) where resource.attributes["host.name"] != nil
        ```

    -   Put `resource_detection` before that `transform` in the pipeline, with
        the `system` detector and `hostname_sources: [os]`, so that `host.name`
        is the VM's host name as the Ops Agent reports it.

2.  **Fields that are not in the line.** The `regex_parser` operator sets an
    optional named group that did not match to `""`. The Ops Agent omits the
    field. Delete each optional field when it is empty:
    `delete_key(body, "x") where body["x"] == ""`. This also applies to
    `message` (RabbitMQ writes entries with an empty message).

3.  **Lines that do not match.** The Ops Agent sends them as
    `jsonPayload.message`. A `file_log` receiver sends a string body, which
    becomes `textPayload`, and logs an error for each line. Use
    `on_error: send_quiet` on the parser and, for every entry:
    `set(body, {"message": body}) where not IsMap(body)`. Run the field
    statements only for parsed entries (`conditions: [IsMap(body)]`).

4.  **Whitespace.** Set `preserve_leading_whitespaces: true` and
    `preserve_trailing_whitespaces: true`. By default the receiver trims each
    line. Then a regex that expects a trailing space no longer matches (RabbitMQ
    entries with an empty message), and messages lose the spaces or tabs the Ops
    Agent keeps.

5.  **Multi-line entries.**
    -   Use the first rule of the app's multiline parser (`start_state`) as
        `multiline.line_start_pattern`.
    -   Ruby's `^` and `$` match at line breaks; RE2's do not. When the Ops
        Agent's regex is meant to match the first line of an entry only, add
        `(?m)` (RabbitMQ).
    -   The joined entry keeps the line break at its end. Remove it from the
        message: `replace_pattern(body["message"], "\\n$", "")`.

6.  **Time.** Delete the field the time was parsed from
    (`delete_key(body, "time")`): the parser keeps it, the Ops Agent does not.
    When the app writes times without a zone, set `location: UTC` in the
    `timestamp` block, as the Ops Agent reads them.

7.  **Severity.** Set `severity_text` to the Cloud Logging severity the Ops
    Agent's mapping gives, and leave `severity_number` unset. When the Ops Agent
    maps only some levels (`MapValuesExclusive`), set nothing for the others.

8.  **httpRequest.** Build `attributes["gcp.http_request"]` only from fields
    that have a value, and cast `status` with `Int()`. When the response size is
    `-` (a response without a body, such as HEAD or 304), both the Ops Agent and
    the `googlecloud` exporter drop the whole `httpRequest` of that entry.

9.  **Log name.** Set `attributes["gcp.log_name"]` to the receiver type on
    every entry, so that one config can send several logs.

## Metrics

1.  **Start time.** Add `metric_start_time` with
    `strategy: subtract_initial_point`, as the Ops Agent does for these
    receivers.
2.  **Scope.** Set the scope name to `agent.googleapis.com/<app>` and the
    version to `1.0` in a `transform` processor, and set
    `instrumentation_library_labels: true` on the exporter. This gives the same
    `instrumentation_source` and `instrumentation_version` metric labels.
3.  **Resource.** Delete the `service.name`, `service.instance.id`,
    `service.namespace` and `service.version` resource attributes in the metrics
    `transform` processor (or, for a metrics-only `googlecloud` exporter, set
    `metric.service_resource_labels: false`). Set `skip_create_descriptor: true`
    on the exporter. Note that `metric.prefix: workload.googleapis.com` and
    `metric.instrumentation_library_labels: true` are already the exporter's
    defaults in `opentelemetry-operations-go` v0.60.0.
4.  **Same metrics.** Enable, disable, rename and relabel the receiver's
    metrics the way the app's file in the Ops Agent's `apps/` folder does. The
    samples show this per app (for example the MySQL renames, and the Apache
    `server_name` label).
5.  **Metrics from JMX.** See [jmx-metrics.md](jmx-metrics.md).

## The VM

1.  **Read access.** GBOC runs as user `otelcol-google`. The Ops Agent runs as
    root. Give `otelcol-google` the app's group or an ACL on the log folder,
    including a default ACL when the app creates new log files (RabbitMQ and
    MongoDB). Restart GBOC after changing its groups.
2.  **Read positions.** Use the `file_storage` extension for the receivers
    (`storage: file_storage`) and for the exporter's sending queue. Then
    `start_at: beginning` is safe across restarts.
3.  **Only the app.** A sample config collects the app's telemetry and nothing
    else: no host metrics, no syslog.
