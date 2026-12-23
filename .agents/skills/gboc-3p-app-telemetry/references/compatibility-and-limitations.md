# Build compatibility, validation status and limitations

Most of this page is about the six env-parameterised samples (`cassandra`,
`couchdb`, `memcached`, `nginx`, `postgresql`, `redis`). The six checkpointed
samples (`apache`, `elasticsearch`, `mongodb`, `mysql`, `rabbitmq`, `tomcat`)
were tested separately and behave differently in a few ways; they are covered
in "Checkpointed samples" at the end.

Read this before telling anyone that a sample "works". Support depends on the
collector build, and the configs were validated in a narrower way than their
presence in this repository might suggest.

Three different things are reported below and must not be confused:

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

Config validation was run against two builds:

-   **PR #659 build**: built from the head of
    [PR #659](https://github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pull/659)
    (`c9f1a1df`), reports version 0.160.0. Every live ingestion test used this
    build. The PR is an unmerged draft.
-   **master build**: built from `master` at `9c3b6242`, reports version 0.166.0.

No released `otelcol-google` package was tested in either way, and these
results reflect the tested commits rather than current `master`.

| Sample | App receiver it needs | PR #659 build | master build |
| --- | --- | --- | --- |
| [nginx/nginx-gboc-config.yaml](../samples/nginx/nginx-gboc-config.yaml) | `nginx` | Config validates; live test of an earlier version | Config validates; no live test |
| [redis/redis-gboc-config.yaml](../samples/redis/redis-gboc-config.yaml) | `redis` | Config validates; metric receiver checked via local file exporter; live test of an earlier version | Config validates; no live test |
| [cassandra/cassandra-logs-gboc-config.yaml](../samples/cassandra/cassandra-logs-gboc-config.yaml) | none | Config validates; live test of an earlier version | Config validates; no live test |
| [cassandra/cassandra-gboc-config.yaml](../samples/cassandra/cassandra-gboc-config.yaml) | none (`otlp`) | Config validates; live test of an earlier version | Config validates; no live test |
| [postgresql/postgresql-gboc-config.yaml](../samples/postgresql/postgresql-gboc-config.yaml) | `postgresql` | Config validates; metric receiver and transform checked via local file exporter; live test of an earlier version | **Fails**: unknown receiver `postgresql` |
| [couchdb/couchdb-gboc-config.yaml](../samples/couchdb/couchdb-gboc-config.yaml) | `couchdb` | Config validates; live test of an earlier version | **Fails**: unknown receiver `couchdb` |
| [memcached/memcached-gboc-config.yaml](../samples/memcached/memcached-gboc-config.yaml) | `memcached` | Config validates; live test of an earlier version | **Fails**: unknown receiver `memcached` |

So `postgresql-gboc-config.yaml`, `couchdb-gboc-config.yaml` and
`memcached-gboc-config.yaml` **require the PR #659 build** (or a later build
that includes those receivers). "Earlier version" means the config as it was
before the changes listed under "Changes made while packaging"; none of the
packaged files has had a live ingestion test since (only config validation,
workstation checks with sample input, and the local file-exporter
receiver-output check for Redis and PostgreSQL metrics described below).

Third-party app receivers in each build, from `otelcol-google components`:

-   PR #659 build: `active_directory_ds`, `apache`, `couchdb`, `elasticsearch`,
    `iis`, `memcached`, `mongodb`, `mysql`, `nginx`, `postgresql`, `rabbitmq`,
    `redis`, `sqlserver`.
-   master build: `iis`, `nginx`, `redis`.
-   Neither has a `jmx` or `zookeeper` receiver.

Check your own binary rather than relying on this table:

```bash
otelcol-google --version
otelcol-google components | grep -E '^\s+- name: (nginx|redis|postgresql|couchdb|memcached)$'
otelcol-google validate --config=samples/<app>/<app>-gboc-config.yaml    # with the ${env:...} variables set
```

## What the live tests covered, and how they were run

The live tests were manual parity tests on one Debian 12 test VM with the PR
#659 build (`c9f1a1df`, `0.160.0`), each comparing GBOC's output with an Ops
Agent baseline captured on the same VM. Metric values were sampled at different
times under the two agents and judged comparable, never equal.

-   **Not skill executions.** The configs were written by hand from the Ops
    Agent sources and mapping rules. No agent runtime loaded a skill in any
    of these tests, and this skill has not been run end to end.
-   **The collector did not always run as its service user.** Nginx and
    Cassandra ran it as the systemd unit (user `otelcol-google`). CouchDB and
    Memcached ran it as a foreground root process. For PostgreSQL and Redis
    the start method was not recorded. A root process can read log files that
    the unit cannot; see the log-access prerequisite in
    [deploy-and-validate.md](deploy-and-validate.md).
-   **Coverage and procedure gaps:** log parsing and a subset of metric types
    matched the Ops Agent baseline apart from the differences below (only
    Memcached and Cassandra covered every receiver metric type live; multiline
    entries and `WARN`/`ERROR` through the exporter were not exercised for
    CouchDB and Cassandra). In [deploy-and-validate.md](deploy-and-validate.md),
    the `EnvironmentFile=` drop-in (with real credentials), group-based log
    access grants, and Cloud Monitoring `timeSeries` queries with a token
    obtained as documented were not run on a VM (descriptor queries used a
    metadata-server token; available tokens were either rejected by organization
    policy or lacked `monitoring.timeSeries.list`).

## Changes made while packaging (no live ingestion test since)

Compared with the live-tested configs, the packaged env-parameterised files
added `${env:NAME:-default}` parameters and no-default credentials
(`postgresql`, `couchdb`), converted a leftover Ruby-style group in
`nginx_error` to RE2, disabled `redis.commands` and `redis.uptime`, and updated
PostgreSQL to copy `database`, `table` and `index` resource attributes to
metric labels while switching off `service.instance.id`,
`postgresql.index.scans` and `postgresql.index.size` (relying on default
`0.160.0` feature gates `receiver.postgresql.useOTelSemconv` and
`receiver.postgresql.separateSchemaAttr` off).

Beyond config validation, local checks were run with the PR #659 build (none is
a live ingestion test or full end-to-end parity):

-   **Workstation checks:** `nginx-gboc-config.yaml` produced records identical
    to the pre-packaging config on ten sample lines across both builds; a
    stand-in Redis server confirmed the two disabled metrics absent; synthetic
    PostgreSQL metrics confirmed label copying and showed same-named indexes
    colliding across schemas (why index metrics are disabled); systemd 262
    `EnvironmentFile=` value handling was checked for
    [collector.env.example](../samples/collector.env.example).
-   **VM receiver-output check (`otelcol-google`, local `file` exporter only):**
    a temporary transient unit ran the packaged `redis` and `postgresql`
    receiver blocks and `transform/postgresql_metrics` (PostgreSQL credentials
    loaded from a temporary `root:root` mode `0600` `EnvironmentFile=`; no
    `resourcedetection`, no logs, nothing exported to Google Cloud; temporary
    files and unit removed afterwards with existing services unchanged). Redis
    emitted 24 metric types (`redis.commands` and `redis.uptime` absent);
    PostgreSQL emitted 12 types with `database` on the five per-database types
    (single database) and absent on instance-level types, `service.instance.id`
    absent, index metrics disabled and absent, and no observed duplicate series
    identities or collector errors. **Explicitly unverified:** PostgreSQL
    table-label parity (no user tables), `postgresql.bgwriter.duration` parity
    (no baseline points), multi-database label separation, and Cloud Monitoring
    export.

## Known differences from the Ops Agent

Seen in the live tests of the env-parameterised samples; expect them, and
record them in reports.

| Area | Ops Agent | GBOC with these configs |
| --- | --- | --- |
| Log labels (all apps with logs) | `compute.googleapis.com/resource_name` | No such label; `log.file.name` instead |
| Metric instrumentation labels (native receivers) | `agent.googleapis.com/<app>`, version `1.0` | The receiver's own scope name and the collector version |
| Metric instrumentation labels (JMX scraper path) | `agent.googleapis.com/cassandra`, `1.0` | Same, set by the scope transform |
| PostgreSQL metric labels | `database` on `backends`, `commits`, `db_size`, `rollbacks` and `table.count`; no `service_instance_id` | In the live test: no `database` label, and `service_instance_id` on every type. The packaged config maps `database` and switches off `service.instance.id`; confirmed in the local file-exporter receiver-output check (single database), with Cloud Monitoring export still **unverified** |
| `postgresql.bgwriter.duration` | No points in the baseline. The Ops Agent documentation lists it as CUMULATIVE/INT64 | Reported as CUMULATIVE/DOUBLE in the live test and emitted as `sum/double` in the local file-exporter receiver-output check. **Unverified:** without baseline points, its kind, value type and labels could not be compared, and Cloud Monitoring export was not re-tested. The config exports it unchanged |
| PostgreSQL table-level metric types (`blocks_read`, `operations`, `rows`, `table.size`, `table.vacuum.count`) | None reported: the test database had no tables. Documented labels: `database`, `table` | None reported in the live test or the local file-exporter receiver-output check (no user tables). The config maps `database` and `table` as the Ops Agent source does. The receiver's `table` value is `schema.table`, so these series do not collide. **Unverified** against a baseline (including whether the Ops Agent's `table` values have the same form) and through Cloud Monitoring export |
| PostgreSQL index-level metric types (`index.scans`, `index.size`) | None reported. Documented labels: `database`, `table`, `index` | **Switched off in the config** (disabled and absent in the local file-exporter receiver-output check; the test database also had no user tables). With its default settings the receiver identifies an index without its schema, so identically named indexes on identically named tables in two schemas of one database would be exported as one series. Re-enable the two types only where such names cannot repeat; the `index` mapping is already in place |
| Redis metric types | Excludes `redis.commands` and `redis.uptime` | Both were reported in the live test. The packaged config disables them; both were absent (24 metric types emitted) in the local file-exporter receiver-output check, with Cloud Monitoring export still **unverified** |
| Cumulative metric start time | Ops Agent start | Resets when the collector (or JMX scraper) starts |
| CouchDB `httpRequest.serverIp` on scrape requests | Reflects the Ops Agent's endpoint host | Reflects the host in `GBOC_COUCHDB_ENDPOINT` |
| Memcached VM | Default `syslog` stream collected | Not collected by `memcached-gboc-config.yaml` |
| Cassandra metric descriptors and counters | — | Descriptor units changed and a counter rate spike at scraper start; see [jmx-metrics.md](jmx-metrics.md) |

## Checkpoint, restart and downtime limitations

The env-parameterised samples keep the collection behaviour used in the live
tests. Do not change it without telling the user what changes and what becomes
untested.

-   **Logs start at the end of each file, with no checkpoint.** Every `filelog`
    receiver in the env-parameterised samples uses `start_at: end` and no
    `storage` extension. Whenever the collector starts, it begins at the
    current end of each file.
-   **Lines written while the collector is not running are not collected.**
    That covers the gap between stopping the Ops Agent and starting the
    collector, a collector restart, and any outage. This loss was not observed
    in the live tests only because no log line happened to be written in those
    windows; it was not exercised.
-   **The alternatives change behaviour and were not tested for these apps.** A
    [`file_storage`](https://github.com/open-telemetry/opentelemetry-collector-contrib/tree/main/extension/storage/filestorage)
    extension with `storage:` on each receiver would keep offsets across
    restarts. `start_at: beginning` would re-read whole files on first start
    and duplicate entries the Ops Agent already delivered.
-   **Metrics have a gap at every switch.** At least one collection interval is
    missed at cutover and at a JMX scraper restart (103 s between points was
    observed). How long the gap is at cutover depends on how quickly the
    collector is started after the Ops Agent stops.
-   **Cumulative metrics restart.** Start times reset at every collector or
    scraper start; on the JMX path this showed as a rate spike.
-   **Units are started, not enabled.** The cutover drop-in stays in place
    until the restoration step removes it.

## Untested cases

-   The packaged env-parameterised samples in a live ingestion test: only
    earlier versions ran live. The smallest useful check is one short cutover
    with `nginx-gboc-config.yaml` (parameters, regex fix, log read access) and
    one with `postgresql-gboc-config.yaml` or `couchdb-gboc-config.yaml`
    (credentials from an environment file).
-   Cloud Monitoring export (and full end-to-end parity) for the Redis and
    PostgreSQL metric changes listed under "Changes made while packaging"; the
    VM receiver-output check wrote only to a local file exporter.
-   PostgreSQL table-label parity (no user tables were present),
    `postgresql.bgwriter.duration` parity (no Ops Agent baseline points), and
    multi-database PostgreSQL output (only one database was present in the
    receiver-output check).
-   Any live run on the master build (`9c3b6242`, `0.166.0`), current `master`,
    or a released package.
-   Credentials delivered through `EnvironmentFile=` in the `otelcol-google`
    systemd drop-in (a temporary transient unit used a root-only
    `EnvironmentFile=` during the receiver-output check, not the unit drop-in),
    and log access granted through a group.
-   Multiline entries and WARNING/ERROR severities through the exporter, for
    CouchDB and Cassandra.
-   Crash or kill recovery, longer outages, behaviour after a VM reboot.
-   Log rotation reconciled for loss or duplicates.
-   Checkpointing with `file_storage` on the env-parameterised samples.
-   More than one VM, OS or application instance; load above idle.
-   The JMX-specific cases listed in [jmx-metrics.md](jmx-metrics.md).

## Checkpointed samples

The six checkpointed configs under [../samples/](../samples/README.md) (Apache,
Elasticsearch, MongoDB, MySQL, RabbitMQ and Tomcat) were written and tested
separately from the env-parameterised samples above.

### Build each checkpointed sample needs

| Sample | App receiver it needs | PR #659 build | master build |
| --- | --- | --- | --- |
| `apache/apache-gboc-config.yaml` | `apache` | Config validates; live test | Not run; `apache` is not in the master build's receiver list above |
| `elasticsearch/elasticsearch-gboc-config.yaml` | `elasticsearch` | Config validates; live test | Not run; `elasticsearch` is not in that list |
| `mongodb/mongodb-gboc-config.yaml` | `mongodb` | Config validates; live test | Not run; `mongodb` is not in that list |
| `mysql/mysql-gboc-config.yaml` | `mysql` | Config validates; live test | Not run; `mysql` is not in that list |
| `rabbitmq/rabbitmq-gboc-config.yaml` | `rabbitmq` | Config validates; live test | Not run; `rabbitmq` is not in that list |
| `tomcat/tomcat-gboc-config.yaml` | none (`otlp`) | Config validates; live test of an earlier version | Not run |

These samples also use the `file_storage` extension and, for Tomcat, the
`metrics_transform` processor. Config validation was run on a workstation with
the PR #659 binary, with a placeholder value for the password variable.

### What the live tests covered

Each sample was run on a test VM with the PR #659 build and compared with an
Ops Agent baseline from the same VM: log entries seen from both agents field by
field, and metric types by kind, value type, resource and labels. Versions,
counts and the entries that differ are in
[../samples/README.md](../samples/README.md). The run scripts started the
collector through its `otelcol-google` systemd unit.

For Tomcat, "an earlier version" means the live comparison used scraper
1.62.1-alpha with a properties file for its settings. The environment file,
loopback JMX and hardened unit in the sample were checked afterwards for
metrics only, with scraper 1.63.0-alpha; see [jmx-metrics.md](jmx-metrics.md).
The sample header installs v1.63.0 with the same checksum check as
[jmx-metrics.md](jmx-metrics.md).

### How the two sample conventions differ

| Area | Env-parameterised samples | Checkpointed samples |
| --- | --- | --- |
| Where logs are read from | End of file, no checkpoint | Start of file, with a `file_storage` checkpoint under `/var/lib/otelcol-google`; the exporter's sending queue uses the same storage |
| First start after the Ops Agent | Lines written before the start are not collected | The whole file is read, so entries the Ops Agent already sent are sent again unless the log is rotated or the checkpoint is prepared first |
| Log labels | `log.file.name`; no `compute.googleapis.com/resource_name` | `compute.googleapis.com/resource_name` and `logging.googleapis.com/instrumentation_source` set as the Ops Agent does; no file-name label |
| Metric instrumentation labels (native receivers) | The receiver's own scope name and the collector version | `agent.googleapis.com/<app>`, version `1.0`, set by a scope transform |
| Parameters | `${env:NAME:-default}` variables | Fixed values on lines marked `CHANGE ME` |
| Credentials | `${env:NAME}` from a root-only environment file named in a systemd drop-in | `${env:<APP>_PASSWORD}` from `/etc/otelcol-google/otelcol-google.conf` (mode 0640, group `otelcol-google`) |

### Not tested for the checkpointed samples

-   Any run on the master build or a released package.
-   The Tomcat sample's files together in their packaged form.
-   MariaDB log formats with the MySQL sample; MySQL replication metrics.
-   Clusters, more than one VM per app, load above idle.
-   Two or more samples merged into one config.
