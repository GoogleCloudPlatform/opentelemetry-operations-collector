# Build compatibility, validation status and limitations

Most of this page is about the configs in `examples/`. The configs in
`samples/` were tested separately and behave differently in a few ways; they
are covered in "Configs in `samples/`" at the end.

Read this before telling anyone that an example "works". Support depends on the
collector build, and the examples were validated in a narrower way than their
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

## Which collector build each example needs

Config validation was run on 2026-12-10 against two builds:

-   **PR #659 build**: built from the head of
    [PR #659](https://github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pull/659)
    (`c9f1a1df`), reports version 0.160.0. Every live ingestion test used this
    build. The PR is an unmerged draft.
-   **master build**: built from `master` at `9c3b6242`, reports version 0.166.0.

No released `otelcol-google` package was tested in either way.

| Example | App receiver it needs | PR #659 build | master build |
| --- | --- | --- | --- |
| [nginx.yaml](../examples/nginx.yaml) | `nginx` | Config validates; live test of an earlier version | Config validates; no live test |
| [redis.yaml](../examples/redis.yaml) | `redis` | Config validates; metric receiver checked via local file exporter; live test of an earlier version | Config validates; no live test |
| [cassandra-logs.yaml](../examples/cassandra-logs.yaml) | none | Config validates; live test of an earlier version | Config validates; no live test |
| [cassandra-jmx.yaml](../examples/cassandra-jmx.yaml) | none (`otlp`) | Config validates; live test of an earlier version | Config validates; no live test |
| [postgresql.yaml](../examples/postgresql.yaml) | `postgresql` | Config validates; metric receiver and transform checked via local file exporter; live test of an earlier version | **Fails**: unknown receiver `postgresql` |
| [couchdb.yaml](../examples/couchdb.yaml) | `couchdb` | Config validates; live test of an earlier version | **Fails**: unknown receiver `couchdb` |
| [memcached.yaml](../examples/memcached.yaml) | `memcached` | Config validates; live test of an earlier version | **Fails**: unknown receiver `memcached` |

So `postgresql.yaml`, `couchdb.yaml` and `memcached.yaml` **require the PR #659
build** (or a later build that includes those receivers). "Earlier version"
means the config as it was before the changes listed under "Changes made while
packaging"; none of the packaged files has had a live ingestion test since
(only config validation, workstation checks with sample input, and the local
file-exporter receiver-output check for Redis and PostgreSQL metrics described
below).

The config validation was run both on a workstation and on the test VM, there
by the VM's own PR #659 binary as the `otelcol-google` user.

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
otelcol-google validate --config=examples/<app>.yaml    # with the ${env:...} variables set
```

## What the live tests covered, and how they were run

The live tests were manual parity tests on one Debian 12 test VM in November
and December 2026, with the PR #659 build. Each compared GBOC's output with an
Ops Agent baseline captured on the same VM.

-   **Not skill executions.** The configs were written by hand from the Ops
    Agent sources and mapping rules. No agent runtime loaded a skill in any
    of these tests, and this skill has not been run end to end.
-   **The collector did not always run as its service user.** Nginx and
    Cassandra ran it as the systemd unit (user `otelcol-google`). CouchDB and
    Memcached ran it as a foreground root process. For PostgreSQL and Redis
    the start method was not recorded. A root process can read log files that
    the unit cannot; see the log-access prerequisite in
    [deploy-and-validate.md](deploy-and-validate.md).

| App (date) | Compared with the Ops Agent baseline | Result | Not covered |
| --- | --- | --- | --- |
| Nginx (2026-11-04) | Log names; access `httpRequest` for a 200 and a 404; error severity and payload fields; four metric types at 60 s | Match, apart from the differences below | Other severities; multi-day delivery |
| PostgreSQL (2026-11-06) | Log name; payload fields and types; `ERROR` and `STATEMENT` severity; three metric types (`backends`, `db_size`, `commits`) at 60 s | Match, apart from the differences below | The receiver's other metric types; multiline entries |
| Redis (2026-11-12) | Log name; payload fields and types; `*` → `NOTICE`; three metric types (`clients.connected`, `memory.used`, `commands.processed`) at 60 s | Match, apart from the differences below | The receiver's other metric types; other severities |
| CouchDB (2026-11-17) | Log name; access and general payload fields; `httpRequest` fields; `INFO` and `NOTICE`; all 29 entries in one window; eight metric types with kinds, value types and labels | Match, apart from the differences below | Multiline entries and `WARNING`/`ERROR` through the exporter |
| Memcached (2026-11-20) | Ten metric types (20 series): kinds, value types, labels, resource, 60 s spacing; `operation_hit_ratio` absent | Match, apart from the differences below | Logs: none exist for this app |
| Cassandra (2026-12-09) | 32 metric types (72 series); three log names with payload fields and severities; 672 source log entries reconciled as delivered exactly once; scraper and collector restarts | Match, apart from the differences below | Multiline entries; `WARN`/`ERROR`; crash recovery; outages |

Metric values were sampled at different times under the two agents. They were
judged comparable, never equal.

How the commands in [deploy-and-validate.md](deploy-and-validate.md) relate to
those tests:

| Step | Status |
| --- | --- |
| Stop and start the Ops Agent; systemd drop-in pointing the collector unit at a config; start the collector; start the JMX scraper | Used in the Cassandra live test |
| `validate` as `otelcol-google`, on a staged file and with placeholder credentials passed through `sudo --preserve-env` | Run on the test VM |
| Log read check with `sudo -u otelcol-google test -r` | Run on the test VM |
| Pinned JMX scraper download with checksum | Used in the Cassandra live test |
| `gcloud logging read` query | Run against the test project |
| `EnvironmentFile=` line in the drop-in, with real credentials | **Not run on a VM in a drop-in.** A temporary transient systemd unit loaded real PostgreSQL credentials from a root-only (`root:root`, mode 0600) `EnvironmentFile=` during the 2026-12-10 receiver-output check; how systemd and the collector treat special characters was checked on a workstation (systemd 262, PR #659 binary) and is summarised in `collector.env.example` |
| Granting log access through a group | **Not run on a VM.** The owners and modes listed in `deploy-and-validate.md` were read from the test VM |
| Cloud Monitoring descriptor queries | Run with a service-account token from the metadata server |
| Cloud Monitoring time-series query | **Not run with a token obtained as documented.** The API accepted the request parameters, but the available tokens were either rejected by organization policy or lacked `monitoring.timeSeries.list` |

## Changes made while packaging (no live ingestion test since)

The packaged examples differ from the configs used in the live tests:

1.  **Parameters.** Paths, endpoints and credentials are now
    `${env:NAME:-default}` values. Defaults are the Ops Agent's defaults (or
    the validated loopback endpoints), which for Nginx (log paths, status URL)
    and PostgreSQL (log glob) differ from the test-specific values used live.
2.  **Credentials.** The PostgreSQL and CouchDB user names and passwords moved
    from literals to `${env:...}` with no default, so a missing value fails
    validation with an error that names the missing user name or password.
3.  **One regex fix.** A leftover Ruby-style `(?<message>...)` group in the
    `nginx_error` regex became `(?P<message>...)`.
4.  **Redis metric set.** `redis.yaml` disables `redis.commands` and
    `redis.uptime`, which the Ops Agent excludes (`apps/redis.go`). The config
    used live reported both.
5.  **PostgreSQL metric labels.** `postgresql.yaml` copies the receiver's
    database, table and index name resource attributes to `database`, `table`
    and `index` labels on the data points of that resource (the Ops Agent's
    three mappings in `apps/postgresql.go`), and switches off the receiver's
    `service.instance.id` resource attribute. The config used live did
    neither. The mapping relies on the receiver's default resource model in
    0.160.0 (feature gates `receiver.postgresql.useOTelSemconv` and
    `receiver.postgresql.separateSchemaAttr` off); where an attribute is
    absent, no label is set.
6.  **PostgreSQL index metrics switched off.** `postgresql.yaml` disables
    `postgresql.index.scans` and `postgresql.index.size`; see "Known
    differences". The config used live left them on, but the test database
    had no tables, so none were reported.
7.  **Comments and headers** only, otherwise.

Beyond config validation, these local checks were made on a workstation with
the PR #659 build. They show what the configs do with sample input; none of
them is a live ingestion test.

-   `nginx.yaml` with a file exporter and ten sample lines produced records
    identical to the pre-packaging config, on both builds.
-   The `redis` receiver block, run against a stand-in server that answers
    `INFO` with sample values, produced the same metric names as before the
    change except the two disabled ones.
-   The `transform/postgresql_metrics` processor, fed synthetic metrics laid
    out like the receiver's resources, added `database`, `table` and `index`
    only to data points whose resource carries the matching attribute and
    changed nothing else. Same-named tables in two schemas stayed distinct.
    Same-named indexes in two schemas came out with identical labels, which is
    why the index metric types are switched off. No PostgreSQL server was
    involved in that workstation check.

### VM receiver-output check for Redis and PostgreSQL metrics (2026-12-10)

On 2026-12-10, a temporary transient collector unit running as `otelcol-google`
on the test VM (PR #659 build) checked the real Redis and PostgreSQL receiver
output using the `redis` receiver, `postgresql` receiver and
`transform/postgresql_metrics` processor copied verbatim from
[redis.yaml](../examples/redis.yaml) and
[postgresql.yaml](../examples/postgresql.yaml), with PostgreSQL credentials
supplied via a temporary root-only (`root:root`, mode 0600) `EnvironmentFile=`.
The config used only a local `file` exporter—no `resourcedetection`, no log
pipelines, and nothing exported to Google Cloud—and captured a single initial
scrape cycle.

-   **Redis:** 24 metric types collected; `redis.commands` and `redis.uptime`
    were absent. (The 24 metric names, metric label keys and series counts
    matched the saved Ops Agent baseline.)
-   **PostgreSQL:** 12 metric types collected; the `database` label was present
    on the five expected per-database types (`postgresql.backends`,
    `postgresql.commits`, `postgresql.db_size`, `postgresql.rollbacks` and
    `postgresql.table.count`, across the single database present) and absent on
    the instance-level types (`postgresql.bgwriter.*`,
    `postgresql.connection.max` and `postgresql.database.count`).
    `service.instance.id` was absent from every PostgreSQL resource. Index
    metric types (`postgresql.index.scans` and `postgresql.index.size`) were
    disabled and absent. (Excluding `postgresql.bgwriter.duration`, the other
    11 metric names, metric label keys and series counts matched the saved Ops
    Agent baseline.)
-   **Series uniqueness and errors:** no duplicate series identities were
    observed in the captured scrape, and no collector errors appeared in the
    temporary unit's journal.
-   **Cleanup:** temporary files, the output directory and the transient unit
    were removed afterwards, and before/after snapshots confirmed existing
    service states were unchanged.

This check observes receiver and transform output written to a local file only;
it is **not** a live ingestion test and **not** full end-to-end parity with the
Ops Agent. The following remain explicitly unverified:

-   **Table-label parity:** the test database had no user tables, so none of the
    table-level metric types (`blocks_read`, `operations`, `rows`, `table.size`,
    `table.vacuum.count`) was emitted.
-   **`postgresql.bgwriter.duration` parity:** emitted as `sum/double`, with no
    Ops Agent baseline points to compare against.
-   **Cloud Monitoring export:** the `googlecloud` exporter and Cloud
    Monitoring ingestion and storage were not exercised (nor was multi-database
    label separation, since only one database was present).

## Known differences from the Ops Agent

Seen in the live tests of the `examples/` configs; expect them, and record them
in reports.

| Area | Ops Agent | GBOC with these configs |
| --- | --- | --- |
| Log labels (all apps with logs) | `compute.googleapis.com/resource_name` | No such label; `log.file.name` instead |
| Metric instrumentation labels (native receivers) | `agent.googleapis.com/<app>`, version `1.0` | The receiver's own scope name and the collector version |
| Metric instrumentation labels (JMX scraper path) | `agent.googleapis.com/cassandra`, `1.0` | Same, set by the scope transform |
| PostgreSQL metric labels | `database` on `backends`, `commits`, `db_size`, `rollbacks` and `table.count`; no `service_instance_id` | In the live test: no `database` label, and `service_instance_id` on every type. The packaged example maps `database` and switches off `service.instance.id`; confirmed in the 2026-12-10 local file-exporter receiver-output check (single database), with Cloud Monitoring export still **unverified** |
| `postgresql.bgwriter.duration` | No points in the baseline. The Ops Agent documentation lists it as CUMULATIVE/INT64 | Reported as CUMULATIVE/DOUBLE in the live test and emitted as `sum/double` in the 2026-12-10 receiver-output check. **Unverified:** without baseline points, its kind, value type and labels could not be compared, and Cloud Monitoring export was not re-tested. The example exports it unchanged |
| PostgreSQL table-level metric types (`blocks_read`, `operations`, `rows`, `table.size`, `table.vacuum.count`) | None reported: the test database had no tables. Documented labels: `database`, `table` | None reported in the live test or the 2026-12-10 receiver-output check (no user tables). The example maps `database` and `table` as the Ops Agent source does. The receiver's `table` value is `schema.table`, so these series do not collide. **Unverified** against a baseline (including whether the Ops Agent's `table` values have the same form) and through Cloud Monitoring export |
| PostgreSQL index-level metric types (`index.scans`, `index.size`) | None reported. Documented labels: `database`, `table`, `index` | **Switched off in the example** (disabled and absent in the 2026-12-10 receiver-output check; the test database also had no user tables). With its default settings the receiver identifies an index without its schema, so identically named indexes on identically named tables in two schemas of one database would be exported as one series. Re-enable the two types only where such names cannot repeat; the `index` mapping is already in place |
| Redis metric types | Excludes `redis.commands` and `redis.uptime` | Both were reported in the live test. The packaged example disables them; both were absent (24 metric types emitted) in the 2026-12-10 local file-exporter receiver-output check, with Cloud Monitoring export still **unverified** |
| Cumulative metric start time | Ops Agent start | Resets when the collector (or JMX scraper) starts |
| CouchDB `httpRequest.serverIp` on scrape requests | Reflects the Ops Agent's endpoint host | Reflects the host in `GBOC_COUCHDB_ENDPOINT` |
| Memcached VM | Default `syslog` stream collected | Not collected by `memcached.yaml` |
| Cassandra metric descriptors and counters | — | Descriptor units changed and a counter rate spike at scraper start; see [jmx-metrics.md](jmx-metrics.md) |

## Checkpoint, restart and downtime limitations

The examples keep the collection behaviour used in the live tests. Do not
change it without telling the user what changes and what becomes untested.

-   **Logs start at the end of each file, with no checkpoint.** Every `filelog`
    receiver in `examples/` uses `start_at: end` and no `storage` extension. Whenever the
    collector starts, it begins at the current end of each file.
-   **Lines written while the collector is not running are not collected.**
    That covers the gap between stopping the Ops Agent and starting the
    collector, a collector restart, and any outage. This loss was not observed
    in the live tests only because no log line happened to be written in those
    windows; it was not exercised.
-   **The alternatives change behaviour and were not tested.** A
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

-   The packaged examples in a live ingestion test: only earlier versions ran
    live. The smallest useful check is one short cutover with `nginx.yaml`
    (parameters, regex fix, log read access) and one with `postgresql.yaml` or
    `couchdb.yaml` (credentials from an environment file).
-   Cloud Monitoring export (and full end-to-end parity) for the Redis and
    PostgreSQL metric changes listed under "Changes made while packaging"; the
    2026-12-10 check wrote only to a local file exporter.
-   PostgreSQL table-label parity (no user tables were present),
    `postgresql.bgwriter.duration` parity (no Ops Agent baseline points), and
    multi-database PostgreSQL output (only one database was present in the
    2026-12-10 check).
-   Any live run on the master build or a released package.
-   Credentials delivered through `EnvironmentFile=` in the `otelcol-google`
    systemd drop-in (a temporary transient unit used a root-only
    `EnvironmentFile=` during the 2026-12-10 check, not the unit drop-in), and
    log access granted through a group.
-   Multiline entries and WARNING/ERROR severities through the exporter, for
    CouchDB and Cassandra.
-   Crash or kill recovery, longer outages, behaviour after a VM reboot.
-   Log rotation reconciled for loss or duplicates.
-   Checkpointing with `file_storage`.
-   More than one VM, OS or application instance; load above idle.
-   The JMX-specific cases listed in [jmx-metrics.md](jmx-metrics.md).

## Configs in `samples/`

The seven configs under [../samples/](../samples/README.md) (Apache,
Elasticsearch, MongoDB, MySQL, RabbitMQ, Tomcat and Vault) were written and
tested separately from the examples above.

### Build each sample needs

| Sample | App receiver it needs | PR #659 build | master build |
| --- | --- | --- | --- |
| `apache/apache-gboc-config.yaml` | `apache` | Config validates; live test | Not run; `apache` is not in the master build's receiver list above |
| `elasticsearch/elasticsearch-gboc-config.yaml` | `elasticsearch` | Config validates; live test | Not run; `elasticsearch` is not in that list |
| `mongodb/mongodb-gboc-config.yaml` | `mongodb` | Config validates; live test | Not run; `mongodb` is not in that list |
| `mysql/mysql-gboc-config.yaml` | `mysql` | Config validates; live test | Not run; `mysql` is not in that list |
| `rabbitmq/rabbitmq-gboc-config.yaml` | `rabbitmq` | Config validates; live test | Not run; `rabbitmq` is not in that list |
| `tomcat/tomcat-gboc-config.yaml` | none (`otlp`) | Config validates; live test of an earlier version | Not run |
| `vault/vault-gboc-config.yaml` | `prometheus` | Config validates; local metric check and live run (time-series reads blocked) | Not run (`prometheus` is in the master spec) |

The samples also use the `file_storage` extension and, for Tomcat and Vault,
the `metrics_transform` processor. Config validation was run on a workstation
with the PR #659 binary (and on the test VM as `otelcol-google` for Vault),
with a placeholder value for credential environment variables.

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

For Vault (`2.2.3` on Debian 12, Ops Agent `2.73.0~debian12`, GBOC `v0.160.0`),
testing required Prometheus telemetry with `disable_hostname = true`, a scoped
read-only `sys/metrics` token via `${env:VAULT_TOKEN}` in a restricted
`EnvironmentFile=`, and `otelcol-google` read access to the JSON audit log.
Live validation delivered `58 / 58` `vault_audit` entries without observed loss
or duplication (`58 / 58` paired replay metadata matches; `50 / 58` identical
payloads and `8 / 58` KV v2 responses retaining explicit JSON `null` fields
omitted by the Ops Agent), verified all `8` observed metric types locally via a
`file` exporter, and completed `5` 60-second live scrapes with `0` collector or
exporter errors across the same `8` Cloud Monitoring descriptors (with
`vault.core.leader.duration` and `vault.token.revoke.time` updated to unit `ms`
versus unset in the Ops Agent; `vault.memory.usage` remains unset for both).
Cloud Monitoring time-series parity remains unverified because read access is
blocked.

### How the samples differ from the examples

| Area | `examples/` | `samples/` |
| --- | --- | --- |
| Where logs are read from | End of file, no checkpoint | Start of file, with a `file_storage` checkpoint under `/var/lib/otelcol-google`; the exporter's sending queue uses the same storage |
| First start after the Ops Agent | Lines written before the start are not collected | The whole file is read, so entries the Ops Agent already sent are sent again unless the log is rotated or the checkpoint is prepared first |
| Log labels | `log.file.name`; no `compute.googleapis.com/resource_name` | `compute.googleapis.com/resource_name` and `logging.googleapis.com/instrumentation_source` set as the Ops Agent does; no file-name label |
| Metric instrumentation labels (native receivers) | The receiver's own scope name and the collector version | `agent.googleapis.com/<app>`, version `1.0`, set by a scope transform |
| Parameters | `${env:NAME:-default}` variables | Fixed values on lines marked `CHANGE ME` |
| Credentials | `${env:NAME}` from a root-only environment file named in a systemd drop-in | `${env:<APP>_PASSWORD}` from `/etc/otelcol-google/otelcol-google.conf` (mode 0640, group `otelcol-google`), or `${env:VAULT_TOKEN}` from a restricted `EnvironmentFile=` / `otelcol-google.conf` for Vault |

### Not tested for the samples

-   Any run on the master build or a released package.
-   The Tomcat sample's files together in their packaged form.
-   MariaDB log formats with the MySQL sample; MySQL replication metrics.
-   Clusters, more than one VM per app, load above idle.
-   Two or more samples merged into one config.
-   For Vault: Cloud Monitoring time-series parity (read access blocked),
    `vault.token.renew.time`, external storage-backend metrics
    (`vault.storage.operation.*`, untested on local `file` storage), TLS
    scraping, and malformed or multiline audit records.
