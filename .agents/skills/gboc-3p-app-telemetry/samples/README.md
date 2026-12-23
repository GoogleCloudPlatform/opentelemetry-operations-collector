# GBOC sample configurations

This folder has one subfolder per application. Each subfolder holds a
self-contained Google-Built OpenTelemetry Collector (GBOC) configuration for one
third-party application (app telemetry only — no default host metrics or syslog
pipelines).

Two config conventions coexist here (kept unchanged from how each group was
validated):

-   **Checkpointed (`file_storage`, `start_at: beginning`, `CHANGE ME`):**
    `apache`, `elasticsearch`, `mongodb`, `mysql`, `rabbitmq`, `tomcat` — follow
    [parity-rules.md](../references/parity-rules.md).
-   **Env-parameterised (`start_at: end`, no checkpoint):** `cassandra`,
    `couchdb`, `memcached`, `nginx`, `postgresql`, `redis` — parameterised via
    `${env:...}` variables documented in
    [collector.env.example](collector.env.example).

All live VM comparisons targeted the PR #659 test build (`c9f1a1df`, `v0.160.0`)
on a Compute Engine VM; no released `otelcol-google` package was tested. See
[compatibility-and-limitations.md](../references/compatibility-and-limitations.md)
for build receiver support (`PR #659` vs `master`), differences from the Ops
Agent, and remaining validation gaps.

## Summary of validation results

### Checkpointed samples (`file_storage`, `CHANGE ME`)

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

### Env-parameterised samples (`start_at: end`, no checkpoint)

For these six apps, earlier pre-packaging configs were compared against an Ops
Agent baseline on a Debian 12 test VM with the PR #659 (`0.160.0`) build. None
of the packaged files below has had a live ingestion test since packaging
changes (parameterisation, regex fix, and Redis/PostgreSQL metric updates);
all passed `otelcol-google validate` on PR #659 (`0.160.0`), and Redis and
PostgreSQL also had a local file-exporter receiver-output check on the test VM
(not Cloud Monitoring export or full end-to-end parity). Details and unverified
gaps are in
[compatibility-and-limitations.md](../references/compatibility-and-limitations.md).

| App | Files in folder | Live baseline check (pre-packaging) | Packaged-file status and key gaps |
| --- | --- | --- | --- |
| Cassandra | `cassandra-gboc-config.yaml`, `cassandra-logs-gboc-config.yaml`, `jmx-scraper-cassandra.env`, `otel-jmx-scraper-cassandra.service` | 3 log streams (`cassandra_system`, `cassandra_debug`, `cassandra_gc`) and 32 metric types via JMX Metric Scraper `v1.63.0` + OTLP | Config validated on PR #659 and `master` (`9c3b6242`, `0.166.0`); no live test since packaging; multiline/`WARN`/`ERROR` untested; see [jmx-metrics.md](../references/jmx-metrics.md) |
| CouchDB | `couchdb-gboc-config.yaml` | `couchdb` log and 8 metric types (collector ran as root) | Config validated on PR #659 only (requires PR #659 receiver); no live test since packaging; `EnvironmentFile=` drop-in and multiline/`WARNING`/`ERROR` untested |
| Memcached | `memcached-gboc-config.yaml` | 10 metric types (`operation_hit_ratio` disabled; collector ran as root; no app logs) | Config validated on PR #659 only (requires PR #659 receiver); no live test since packaging |
| Nginx | `nginx-gboc-config.yaml` | `nginx_access`, `nginx_error` and 4 metric types | Config validated on PR #659 and `master` (`0.166.0`) plus local 10-line file-exporter check; no live test since packaging (includes `nginx_error` RE2 fix and env defaults) |
| PostgreSQL | `postgresql-gboc-config.yaml` | `postgresql_general` log and 3 metric types (start user unrecorded) | Config validated on PR #659 only; local file-exporter check on VM confirmed `database` labels on the 5 per-database types (single DB), no `service.instance.id`, index metrics disabled/absent; table-label parity, `bgwriter.duration` parity, multi-DB separation, and Cloud Monitoring export remain **unverified** |
| Redis | `redis-gboc-config.yaml` | `redis` log and 3 metric types (start user unrecorded) | Config validated on PR #659 and `master` (`0.166.0`); local file-exporter check on VM confirmed 24 metric types with `redis.commands` and `redis.uptime` absent; Cloud Monitoring export remains **unverified** |

## How to use a sample

1.  Copy `<app>/<app>-gboc-config.yaml` (or `cassandra-logs-gboc-config.yaml`
    for Cassandra logs only; for JMX apps such as Cassandra and Tomcat, also
    copy the companion `.env` and `.service` files).
2.  Configure paths, endpoints, and credentials according to the sample's
    convention:
    -   **Checkpointed samples (`apache`, `elasticsearch`, `mongodb`, `mysql`,
        `rabbitmq`, `tomcat`):** update lines marked **`CHANGE ME`** and follow
        the `"Before starting GBOC on the VM"` header steps (log read access for
        `otelcol-google`, `/var/lib/otelcol-google`, credentials in
        `/etc/otelcol-google/otelcol-google.conf` with mode `0640`).
    -   **Env-parameterised samples (`cassandra`, `couchdb`, `memcached`,
        `nginx`, `postgresql`, `redis`):** supply required credentials and any
        non-default overrides in a root-only (`0600`) environment file based on
        [collector.env.example](collector.env.example) loaded via
        `EnvironmentFile=` in a systemd drop-in; see
        [deploy-and-validate.md](../references/deploy-and-validate.md).
    Leave the regexes, multiline patterns, and `transform` statements unchanged
    to preserve Ops Agent parity.
3.  Validate before starting or restarting:

    ```bash
    sudo -u otelcol-google /usr/bin/otelcol-google validate --config=/etc/otelcol-google/app.yaml
    ```

    If the config uses `${env:...}` variables, pass them via
    `sudo --preserve-env=...` (with placeholder values for secrets) when
    running `validate`.

## Merging with other apps

To run one sample alongside other pipelines in `/etc/otelcol-google/config.yaml`,
keep a single copy of the shared blocks (`file_storage`, `memory_limiter`,
`resource_detection`, `batch`, `googlecloud`). Note that `apache` and `mysql`
store `file_storage` directly in `/var/lib/otelcol-google`, while `elasticsearch`,
`mongodb`, `rabbitmq`, and `tomcat` use per-app subdirectories under
`/var/lib/otelcol-google/<app>`. Validate the merged configuration on a test VM.

## Adding a new application

Put each new application in its own directory `samples/<app>/` so parallel PRs
do not conflict:

-   Non-JMX apps: `samples/<app>/<app>-gboc-config.yaml`
-   JMX apps: `samples/<app>/<app>-gboc-config.yaml`,
    `samples/<app>/jmx-scraper-<app>.env`, and
    `samples/<app>/otel-jmx-scraper-<app>.service`

Update the table above, and add the app to
[../SKILL.md](../SKILL.md) and
[compatibility-and-limitations.md](../references/compatibility-and-limitations.md).
