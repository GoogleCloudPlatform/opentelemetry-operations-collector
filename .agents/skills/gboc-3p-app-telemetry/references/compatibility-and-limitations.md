# Build compatibility, validation status and limitations

Read this before telling anyone that a sample "works". Support depends on the
collector build, and the configs under [../samples/](../samples/README.md) were
validated against specific test builds rather than a released package or
current `master`.

Three levels of verification are reported below and must not be confused:

-   **Config validation:** `otelcol-google validate` exits 0. The build knows
    every component and accepts the settings. Nothing is collected.
-   **Receiver-output check:** a temporary collector ran selected receiver (and
    transform) blocks against the real local applications on the test VM,
    writing only to a local file exporter. Nothing was exported to Cloud
    Logging or Cloud Monitoring, so this does not verify Cloud Monitoring export
    or full end-to-end parity.
-   **Live ingestion test:** the collector ran on a VM and its output in Cloud
    Logging and Cloud Monitoring was compared with an Ops Agent baseline.

## Which collector build each sample needs

Config validation was checked against two specific builds:

-   **PR #659 build**: built from the head of
    [PR #659](https://github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pull/659)
    (`c9f1a1df`), version `0.160.0` (unmerged draft). Every live ingestion test
    and receiver-output check used this build.
-   **master build**: built from `master` at `9c3b6242`, version `0.166.0`.

No released `otelcol-google` package was tested in either way, and results
below reflect those tested commits rather than current `master`.

| Sample | App receiver | PR #659 (`c9f1a1df`, `0.160.0`) | `master` (`9c3b6242`, `0.166.0`) |
| --- | --- | --- | --- |
| [nginx/nginx-gboc-config.yaml](../samples/nginx/nginx-gboc-config.yaml) | `nginx` | Config validates; live test of earlier config | Config validates; no live test |
| [redis/redis-gboc-config.yaml](../samples/redis/redis-gboc-config.yaml) | `redis` | Config validates; metric receiver checked via local file exporter; live test of earlier config | Config validates; no live test |
| [cassandra/cassandra-logs-gboc-config.yaml](../samples/cassandra/cassandra-logs-gboc-config.yaml) | none | Config validates; live test of earlier config | Config validates; no live test |
| [cassandra/cassandra-gboc-config.yaml](../samples/cassandra/cassandra-gboc-config.yaml) | none (`otlp`) | Config validates; live test of earlier config | Config validates; no live test |
| [postgresql/postgresql-gboc-config.yaml](../samples/postgresql/postgresql-gboc-config.yaml) | `postgresql` | Config validates; metric receiver and transform checked via local file exporter; live test of earlier config | **Fails**: unknown receiver `postgresql` |
| [couchdb/couchdb-gboc-config.yaml](../samples/couchdb/couchdb-gboc-config.yaml) | `couchdb` | Config validates; live test of earlier config | **Fails**: unknown receiver `couchdb` |
| [memcached/memcached-gboc-config.yaml](../samples/memcached/memcached-gboc-config.yaml) | `memcached` | Config validates; live test of earlier config | **Fails**: unknown receiver `memcached` |
| [apache/apache-gboc-config.yaml](../samples/apache/apache-gboc-config.yaml) | `apache` | Config validates; live test | Not run (`apache` absent from checked `master` build) |
| [elasticsearch/elasticsearch-gboc-config.yaml](../samples/elasticsearch/elasticsearch-gboc-config.yaml) | `elasticsearch` | Config validates; live test | Not run (`elasticsearch` absent) |
| [mongodb/mongodb-gboc-config.yaml](../samples/mongodb/mongodb-gboc-config.yaml) | `mongodb` | Config validates; live test | Not run (`mongodb` absent) |
| [mysql/mysql-gboc-config.yaml](../samples/mysql/mysql-gboc-config.yaml) | `mysql` | Config validates; live test | Not run (`mysql` absent) |
| [rabbitmq/rabbitmq-gboc-config.yaml](../samples/rabbitmq/rabbitmq-gboc-config.yaml) | `rabbitmq` | Config validates; live test | Not run (`rabbitmq` absent) |
| [tomcat/tomcat-gboc-config.yaml](../samples/tomcat/tomcat-gboc-config.yaml) | none (`otlp`) | Config validates; live test of earlier scraper setup | Not run |

The six checkpointed samples (`apache`, `elasticsearch`, `mongodb`, `mysql`,
`rabbitmq`, `tomcat`) also require the `file_storage` extension, and `tomcat`
requires the `metrics_transform` processor.

Third-party app receivers in each checked build (`otelcol-google components`):

-   PR #659 (`c9f1a1df`, `0.160.0`): `active_directory_ds`, `apache`,
    `couchdb`, `elasticsearch`, `iis`, `memcached`, `mongodb`, `mysql`,
    `nginx`, `postgresql`, `rabbitmq`, `redis`, `sqlserver`.
-   `master` (`9c3b6242`, `0.166.0`): `iis`, `nginx`, `redis`.
-   Neither has a `jmx` or `zookeeper` receiver.

Always check the target binary rather than relying on the table:

```bash
otelcol-google --version
otelcol-google components | grep -E '^\s+- name: (apache|couchdb|elasticsearch|memcached|mongodb|mysql|nginx|postgresql|rabbitmq|redis)$'
otelcol-google validate --config=samples/<app>/<app>-gboc-config.yaml    # with any ${env:...} variables set
```

## Two sample conventions

All twelve apps live under `samples/<app>/`, but two config styles coexist and
behave differently:

| Area | Env-parameterised (`cassandra`, `couchdb`, `memcached`, `nginx`, `postgresql`, `redis`) | Checkpointed (`apache`, `elasticsearch`, `mongodb`, `mysql`, `rabbitmq`, `tomcat`) |
| --- | --- | --- |
| Where logs are read from | End of file (`start_at: end`), no checkpoint | Start of file (`start_at: beginning`), with a `file_storage` checkpoint under `/var/lib/otelcol-google`; exporter sending queue uses the same storage |
| First start after the Ops Agent | Lines written before start are not collected | Whole existing log file is read, duplicating entries the Ops Agent already sent unless the log is rotated or the checkpoint is prepared first |
| Log labels | `log.file.name`; no `compute.googleapis.com/resource_name` | `compute.googleapis.com/resource_name` and `logging.googleapis.com/instrumentation_source` set to match the Ops Agent; no file-name label |
| Metric instrumentation labels (native receivers) | Receiver's own scope name and collector version | `agent.googleapis.com/<app>`, version `1.0`, via scope transform |
| Parameters | `${env:NAME:-default}` variables | Fixed values on lines marked `CHANGE ME` |
| Credentials | `${env:NAME}` from a root-only (`0600`) file via systemd drop-in `EnvironmentFile=` (see [collector.env.example](../samples/collector.env.example)) | `${env:<APP>_PASSWORD}` from `/etc/otelcol-google/otelcol-google.conf` (mode `0640`, group `otelcol-google`) |

## Validation scope and post-packaging checks

All live tests were manual comparisons against Ops Agent baselines on Compute
Engine VMs using the PR #659 build (`c9f1a1df`, `0.160.0`). No agent runtime
executed this skill end to end. Metric values sampled at different times under
the two agents were judged comparable, not equal. Per-app comparison counts and
notes are in [../samples/README.md](../samples/README.md).

-   **Collector user in live runs:** `nginx`, `cassandra` and the six
    checkpointed samples ran through the `otelcol-google` systemd unit.
    `couchdb` and `memcached` ran as foreground `root`; for `postgresql` and
    `redis` the start method was not recorded. A root process can read logs the
    unit cannot; check and grant read access per
    [deploy-and-validate.md](deploy-and-validate.md).
-   **Packaging changes on the six env-parameterised samples (no live ingestion
    test since):** compared to the earlier live-tested configs, the packaged
    files added `${env:...}` parameters and no-default credentials
    (`postgresql`, `couchdb`), fixed a leftover Ruby group in `nginx_error`,
    disabled `redis.commands` and `redis.uptime`, and updated PostgreSQL to
    copy `database`/`table`/`index` resource attributes to metric labels while
    disabling `service.instance.id`, `postgresql.index.scans` and
    `postgresql.index.size` (relying on default `0.160.0` feature gates
    `receiver.postgresql.useOTelSemconv` and
    `receiver.postgresql.separateSchemaAttr` off).
-   **Local checks on packaged env-parameterised configs (not live ingestion or
    full end-to-end parity):**
    -   *Workstation checks:* `nginx-gboc-config.yaml` sample lines matched
        pre-packaging records on both checked builds; a stand-in Redis server
        confirmed the two disabled metrics absent; synthetic PostgreSQL metrics
        confirmed label copying and showed schema-less index collisions across
        schemas (why index metrics are disabled).
    -   *VM receiver-output check (`otelcol-google`, PR #659, local `file`
        exporter only):* a temporary transient unit ran the packaged `redis`
        and `postgresql` receiver blocks plus `transform/postgresql_metrics`
        (credentials via a temporary `root:root` `0600` `EnvironmentFile=`; no
        `resourcedetection`, no logs, nothing sent to Google Cloud; cleaned up
        with existing services unchanged). Redis emitted 24 metric types
        (`redis.commands` and `redis.uptime` absent). PostgreSQL emitted 12
        types with `database` on the five per-database types (single database)
        and absent on instance-level types, `service.instance.id` absent, index
        metrics disabled and absent, and no observed duplicate series
        identities or collector errors. **Explicitly unverified:** PostgreSQL
        table-label parity (no user tables), `postgresql.bgwriter.duration`
        parity (no baseline points), multi-database separation, and Cloud
        Monitoring export.
-   **Tomcat packaged setup:** the full logs and metrics comparison used JMX
    Metric Scraper `1.62.1-alpha` with a properties file. The packaged `0600`
    environment file, loopback JMX and hardened systemd unit were checked
    separately on metrics only with `1.63.0-alpha` (the sample header installs
    pinned `v1.63.0`). The combined packaged setup has not been re-run end to
    end; see [jmx-metrics.md](jmx-metrics.md).
-   **Procedure steps not run as documented on a VM:** `EnvironmentFile=` in
    the `otelcol-google` systemd drop-in (special-character handling was
    checked on a workstation with systemd 262 and PR #659; see
    [collector.env.example](../samples/collector.env.example)), granting log
    access via group membership, and Cloud Monitoring `timeSeries` queries with
    the documented token flow (descriptor queries used a metadata-server token;
    available tokens were either rejected by organization policy or lacked
    `monitoring.timeSeries.list`).

## Known differences from the Ops Agent

Observed for the six env-parameterised configs; expect and record them in
reports. (For the six checkpointed configs' per-app caveats, see
[../samples/README.md](../samples/README.md).)

| Area | Ops Agent | GBOC with these configs |
| --- | --- | --- |
| Log labels (all env-parameterised apps with logs) | `compute.googleapis.com/resource_name` | No such label; `log.file.name` instead |
| Metric instrumentation labels (native receivers) | `agent.googleapis.com/<app>`, version `1.0` | Receiver's own scope name and collector version |
| Metric instrumentation labels (JMX scraper path) | `agent.googleapis.com/cassandra`, `1.0` | Same, set by scope transform |
| PostgreSQL metric labels | `database` on `backends`, `commits`, `db_size`, `rollbacks` and `table.count`; no `service_instance_id` | Earlier live test lacked `database` and emitted `service_instance_id`. Packaged config maps `database` and switches off `service.instance.id`; confirmed in the local file-exporter check (single database), with Cloud Monitoring export still **unverified** |
| `postgresql.bgwriter.duration` | No points in baseline; docs list CUMULATIVE/INT64 | CUMULATIVE/DOUBLE in earlier live test and `sum/double` in local file-exporter check. **Unverified:** without baseline points, kind/value type/labels could not be compared and Cloud Monitoring export was not re-tested; exported unchanged |
| PostgreSQL table-level metric types (`blocks_read`, `operations`, `rows`, `table.size`, `table.vacuum.count`) | None reported (no user tables); documented labels: `database`, `table` | None reported in live test or local file-exporter check (no user tables). Packaged config maps `database` and `table` (receiver emits `schema.table`, avoiding collisions). **Unverified** against a baseline (including whether Ops Agent `table` values match that form) and through Cloud Monitoring export |
| PostgreSQL index-level metric types (`index.scans`, `index.size`) | None reported; documented labels: `database`, `table`, `index` | **Switched off** (disabled and absent in local file-exporter check; test DB also had no user tables). Default receiver omits schema on index identity, so identically named indexes on identically named tables in two schemas would collide. Re-enable only where names cannot repeat; `index` mapping is already in place |
| Redis metric types | Excludes `redis.commands` and `redis.uptime` | Both reported in earlier live test. Packaged config disables them; both absent (24 types emitted) in local file-exporter check, with Cloud Monitoring export still **unverified** |
| Cumulative metric start time | Ops Agent start | Resets when the collector (or JMX scraper) starts |
| CouchDB `httpRequest.serverIp` on scrape requests | Ops Agent endpoint host | Host in `GBOC_COUCHDB_ENDPOINT` |
| Memcached VM | Default `syslog` stream collected | Not collected by `memcached-gboc-config.yaml` |
| Cassandra metric descriptors and counters | — | Descriptor units changed and counter rate spike at scraper start; see [jmx-metrics.md](jmx-metrics.md) |

## Checkpoint, restart and downtime limitations

Do not change collection behaviour without telling the user what changes and
what becomes untested.

-   **No-checkpoint configs (`start_at: end`):** every `filelog` receiver in
    the six env-parameterised configs starts at the current end of each file
    with no `storage` extension. Lines written while the collector is stopped
    (cutover gap, restart, outage) are not collected; this loss was not
    exercised during testing only because no lines arrived in those windows.
-   **Checkpointed configs (`start_at: beginning` + `file_storage`):** keep
    offsets across restarts, but re-read whole files on first start and
    duplicate entries the Ops Agent already sent unless logs are rotated or
    checkpoints prepared first.
-   **Metrics have a gap at every switch:** at least one collection interval is
    missed at cutover and at a JMX scraper restart (103 s observed between
    points).
-   **Cumulative metrics restart:** start times reset at every collector or
    scraper start; on the JMX path this appeared as a rate spike.
-   **Units are started, not enabled:** the cutover drop-in stays in place
    until the restoration step removes it.

## Untested cases

-   Live ingestion tests for the packaged env-parameterised configs (only
    earlier pre-packaging versions ran live); smallest useful check is a short
    cutover with `nginx-gboc-config.yaml` and one with
    `postgresql-gboc-config.yaml` or `couchdb-gboc-config.yaml`.
-   Cloud Monitoring export and full end-to-end parity for the packaged Redis
    and PostgreSQL metric updates (the VM receiver-output check wrote only to a
    local file exporter).
-   PostgreSQL table-label parity (no user tables), `postgresql.bgwriter.duration`
    parity (no baseline points), and multi-database PostgreSQL label separation
    (single database in the check).
-   Tomcat's packaged files (`tomcat-gboc-config.yaml`, `jmx-scraper-tomcat.env`,
    `otel-jmx-scraper-tomcat.service`) together end to end.
-   Any live run on the `master` build (`9c3b6242`, `0.166.0`), current
    `master`, or a released `otelcol-google` package.
-   `EnvironmentFile=` in the `otelcol-google` systemd drop-in, and granting
    log access through a group.
-   Multiline entries and `WARNING`/`ERROR` severities through the exporter for
    CouchDB and Cassandra; MariaDB log formats and MySQL replication metrics.
-   Crash/kill recovery, longer outages, VM reboots, and log rotation
    reconciled for loss or duplicates.
-   Checkpointing with `file_storage` on the six env-parameterised configs, and
    merging two or more samples into one collector config.
-   Clusters, more than one VM/OS/application instance, and load above idle.
-   JMX-specific untested cases in [jmx-metrics.md](jmx-metrics.md).
