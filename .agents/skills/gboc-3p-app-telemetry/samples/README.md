# Validated GBOC sample configurations

This folder has one subfolder per application. The flat configs in
[../examples/](../examples/) cover other applications and follow different
conventions (environment-variable parameters, no checkpoint); see
[compatibility-and-limitations.md](../references/compatibility-and-limitations.md).

Each subfolder holds a self-contained Google-Built OpenTelemetry Collector
(GBOC) configuration for one third-party application (app telemetry only — no
default host metrics or syslog pipelines). Every sample targets the upstream
receiver components compiled into the GBOC `v0.160.0` test build and was
compared against the Ops Agent on a Compute Engine VM.

## Summary of validation results

All comparisons pair entries from Cloud Logging emitted by the Ops Agent and by
GBOC for the same log files, and compare Cloud Monitoring metric types, kinds,
value types, monitored resources, and label sets.

| App | Validated version / OS | Ops Agent version | Log streams | Paired logs identical | Metric types matching | Sample folder |
| --- | --- | --- | --- | --- | --- | --- |
| Apache | Apache `2.4.68` / Debian 12 | Not recorded | `apache_access`, `apache_error` | `35 / 35` | `13 / 13` (`apache.*`) | `apache/` |
| Elasticsearch | Elasticsearch `9.5.6` / Debian 12 | `2.73.0~debian12` | `elasticsearch_json`, `elasticsearch_gc` | `1008 / 1008` | `68 / 68` (`57 elasticsearch.*`, `11 jvm.*`) | `elasticsearch/` |
| MongoDB | MongoDB `8.0.34` / Debian 12 (kernel `6.1`) | `2.73.0~debian12` | `mongodb` | `425 / 426`<sup>1</sup> | `20 / 21`<sup>2</sup> (`mongodb.*`) | `mongodb/` |
| MySQL | MySQL `8.0.46` / Ubuntu 24.04 | `2.73.0~ubuntu24.04` | `mysql_error`, `mysql_general`, `mysql_slow` | `289 / 303`<sup>3</sup> | `18 / 18` (`mysql.*`)<sup>4</sup> | `mysql/` |
| RabbitMQ | RabbitMQ `3.10.8` / Debian 12 | `2.73.0~debian12` | `rabbitmq` | `814 / 814`<sup>5</sup> | `2 / 2` (`rabbitmq.*`) | `rabbitmq/` |
| Tomcat | Tomcat `10.1.60`, OpenJDK `17.0.21.1` / Debian 12 | `2.73.0~debian12` | `tomcat_system`, `tomcat_access` | `119 / 119`<sup>6</sup> | `23 / 23` (`7 tomcat.*`, `16 jvm.*`)<sup>7</sup> | `tomcat/` |
| Vault | Vault `2.2.3` / Debian 12 | `2.73.0~debian12` | `vault_audit` | `50 / 58`<sup>8</sup> | `8 / 8` local & descriptors; time-series unverified<sup>9</sup> (`vault.*`) | `vault/` |

### Notes

1.  **MongoDB logs (`425 / 426`):** The single difference is a pairing collision
    in the comparison script between two distinct `"Connection accepted"` entries
    logged within the same `0.1 ms` timestamp bucket (differing `connectionId`,
    `connectionCount`, `remote`, and `uuid`). MongoDB `8.0` does not start on
    Linux kernel `6.19` or newer; validate on an older kernel (such as Debian 12,
    kernel `6.1`).
2.  **MongoDB metrics (`20 / 21`):** All 21 metric types are collected. On
    `mongodb.index.access.count`, the upstream `mongodbreceiver` omits the
    `local.startup_log` series that the Ops Agent emitted. The sample remaps the
    newer `db.namespace` / `db_namespace` attribute to `database` so labels match
    the Ops Agent.
3.  **MySQL logs (`289 / 303`):** All 14 differing entries are `mysql_error`
    lines that differ only by 1 nanosecond of timestamp rounding (for example,
    `.127378999Z` vs `.127379Z`). MariaDB writes different log formats and is not
    covered by this sample.
4.  **MySQL metrics (`18 / 18`):** `mysql.replica.sql_delay` and
    `mysql.replica.time_behind_source` are enabled in the sample to match the Ops
    Agent configuration, but replication was not exercised in the single-node
    validation run.
5.  **RabbitMQ logs (`814 / 814`):** `3` Ops Agent entries had no paired GBOC
    entry (`rabbitmq-server*.log` lines without timestamps). On Debian/Ubuntu,
    the package writes `rabbitmq-server*.log` owned by `root`, so give
    `otelcol-google` read ACLs (`setfacl`, plus a default ACL for new/rotated
    files) as shown in the config header.
6.  **Tomcat logs (`119 / 119`):** `5` GBOC-only and `7` Ops Agent-only
    `tomcat_system` lines come from Debian's `catalina.out`, whose
    `[YYYY-MM-DD HH:MM:SS] [level]` format is not parsed by the Ops Agent Tomcat
    parser; both agents emit them unparsed stamped with read time. Responses with
    size `-` (such as `HEAD` or `304`) drop `httpRequest` in both the Ops Agent
    and the `googlecloud` exporter; see the comment in `tomcat-gboc-config.yaml`
    if you prefer to keep `httpRequest` without `responseSize`.
7.  **Tomcat metrics (`23 / 23` via JMX Metric Scraper + OTLP):** The full
    logs + metrics parity run used JMX Metric Scraper `1.62.1-alpha` via a
    properties file (`tomcat.sessions` summed across `context` and toggled from
    `INT64` to `DOUBLE`). This sample adopts the three-file convention
    (`tomcat-gboc-config.yaml`, `jmx-scraper-tomcat.env`,
    `otel-jmx-scraper-tomcat.service`) with a `root:root` `0600` environment file
    and hardened systemd unit (`systemd-analyze security`: `2.9 OK` vs `8.3` for
    only the four baseline directives). The `.env` file, loopback JMX, and
    hardened unit were checked separately on metrics with `1.63.0-alpha` (`23/23`
    arrived, zero GBOC errors). The combined logs + hardened-unit setup has not
    been re-run end to end in this packaged form.
8.  **Vault logs (`50 / 58` paired; `58 / 58` live delivery):** Tested on
    Vault `2.2.3` with GBOC `v0.160.0` using a JSON file audit device readable
    by `otelcol-google` (for example a setgid `vault:otelcol-google` `2750`
    directory with audit `mode=0640`, or POSIX ACLs). All `58 / 58` live-window
    audit records were delivered without observed loss or duplication. On the
    paired replay of the `58` Ops Agent baseline lines, metadata (`logName`,
    `timestamp`, `severity`, `resource`, `labels`) matched for all `58` and
    `50` payloads matched identically; the remaining `8` KV v2 responses
    retained explicit JSON `null` fields (`custom_metadata: null`) that the Ops
    Agent omits. Malformed and multiline audit records were not tested.
9.  **Vault metrics (`8 / 8` local output & descriptors; Cloud Monitoring
    time-series unverified):** Requires Vault Prometheus telemetry with
    hostname prefixes disabled (`prometheus_retention_time`,
    `disable_hostname = true`) and a scoped read-only Bearer token granting
    only `read` on `sys/metrics` via `${env:VAULT_TOKEN}` from a restricted
    environment file. A local `file`-exporter check verified the `8` observed
    `vault.*` metric types, scalar types, labels, and
    `agent.googleapis.com/vault` scope, and the live run completed `5`
    60-second scrapes with `0` collector or exporter errors across the same `8`
    Cloud Monitoring descriptors. GBOC sets unit `ms` on
    `vault.core.leader.duration` and `vault.token.revoke.time` (updating those
    descriptor units from unset, where the Ops Agent passes the metric name as
    the unit); `vault.memory.usage` remains unset for both. Cloud Monitoring
    time-series parity remains unverified because read access is blocked.
    `vault.token.renew.time`, external storage-backend metrics
    (`vault.storage.operation.*`, untested on local `file` storage), and TLS
    scraping remain untested.

## How to use a sample

1.  Copy `<app>/<app>-gboc-config.yaml` (and for JMX apps such as Tomcat, the
    `.env` and `.service` files).
2.  Review and update lines marked **`CHANGE ME`** (log paths, endpoints, user
    names, TLS CA paths). Leave the regexes, multiline patterns, and `transform`
    statements unchanged to preserve Ops Agent parity.
3.  Follow the `"Before starting GBOC on the VM"` instructions in the comment
    header of the YAML file (log read permissions for user `otelcol-google`,
    `/var/lib/otelcol-google` storage directory, monitoring user credentials in
    `/etc/otelcol-google/otelcol-google.conf` with mode `0640`).
4.  Validate before restarting:

    ```bash
    otelcol-google validate --config=/etc/otelcol-google/config.yaml
    ```

    If the config uses `${env:...}` variables for a monitoring password, export
    those variables (or source `/etc/otelcol-google/otelcol-google.conf`) when
    running `validate`.

## Merging with other apps

To run one sample alongside other pipelines in `/etc/otelcol-google/config.yaml`,
keep a single copy of the shared blocks (`file_storage`, `memory_limiter`,
`resource_detection`, `batch`, `googlecloud`). Note that `apache` and `mysql`
store `file_storage` directly in `/var/lib/otelcol-google`, while `elasticsearch`,
`mongodb`, `rabbitmq`, `tomcat`, and `vault` use per-app subdirectories under
`/var/lib/otelcol-google/<app>`. Validate the merged configuration on a test VM.

## Adding a new application

Put each new application in its own directory `samples/<app>/` so parallel PRs
do not conflict:

-   Non-JMX apps: `samples/<app>/<app>-gboc-config.yaml`
-   JMX apps: `samples/<app>/<app>-gboc-config.yaml`,
    `samples/<app>/jmx-scraper-<app>.env`, and
    `samples/<app>/otel-jmx-scraper-<app>.service`

Update the table above, and add the app to
[../SKILL.md](../SKILL.md) and to the samples section of
[compatibility-and-limitations.md](../references/compatibility-and-limitations.md).
