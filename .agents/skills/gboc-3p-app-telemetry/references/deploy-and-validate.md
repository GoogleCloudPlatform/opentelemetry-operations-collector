# Deploying a GBOC config and validating it against the Ops Agent

This is the procedure for switching one test VM from the Ops Agent to GBOC,
comparing what arrives in Cloud Logging and Cloud Monitoring with an Ops Agent
baseline, and putting the VM back. Use a test VM. Steps marked **changes the
VM** need the user's explicit go-ahead: show the exact commands first.

Which of these commands have been exercised on a real VM, and which have not,
is recorded in
[compatibility-and-limitations.md](compatibility-and-limitations.md).

Placeholders: `PROJECT_ID`, `ZONE`, `VM`, `INSTANCE_ID` (numeric:
`gcloud compute instances describe VM --zone ZONE --project PROJECT_ID
--format='value(id)'`), `APP`, `LOG_ID`, and `/etc/otelcol-google/app.yaml` for
the staged config. Run VM commands over
`gcloud compute ssh VM --project PROJECT_ID --zone ZONE`.

## 1. Prerequisites

**Workstation:** the [Google Cloud CLI](https://cloud.google.com/sdk/docs/install),
authenticated, with permission to read logs and metrics in the project (for
example `roles/logging.viewer` and `roles/monitoring.viewer`) and to SSH to the
VM; `curl`.

**VM:**

-   systemd-based Linux with `sudo`. The validated VM ran Debian 12.
-   The Ops Agent installed, running, and already collecting the app's logs and
    metrics. Without a baseline there is nothing to compare with.
-   `otelcol-google` installed but not running: follow
    [Deploy the Google-Built OpenTelemetry Collector on Compute Engine](https://cloud.google.com/stackdriver/docs/instrumentation/opentelemetry-collector-gce),
    or use a build that includes the receivers the config needs (see
    [compatibility-and-limitations.md](compatibility-and-limitations.md)).
-   **Log read access for the collector user.** The collector unit runs as
    `otelcol-google`; the Ops Agent reads logs as root. Files the Ops Agent
    collects may therefore be unreadable to GBOC. On the validated Debian 12
    VM the collector user could read only the Cassandra logs:

    | Logs | Directory | Files | Group whose members can read them |
    | --- | --- | --- | --- |
    | Nginx | `root:adm` 0755 | `www-data:adm` 0640 | `adm` |
    | PostgreSQL | `root:postgres` 1775 | `postgres:adm` 0640 | `adm` |
    | Redis | `redis:adm` 2750 | `redis:adm` 0660 | `adm` |
    | CouchDB | `couchdb:couchdb` 0750 | `couchdb:couchdb` 0644 | `couchdb` |
    | Cassandra | `cassandra:cassandra` 0755 | `cassandra:cassandra` 0644 | not needed |

    The group column follows from the modes; granting access was not exercised.
    Check every log file the config reads, and who owns it:

    ```bash
    sudo -u otelcol-google test -r /var/log/app/app.log && echo readable || echo "NOT readable"
    sudo stat -c '%U:%G %a %n' /var/log/app /var/log/app/app.log
    ```

    Granting access changes the VM, so ask first. One way is to add the
    collector user to the group that `stat` shows, for example
    `sudo usermod -aG adm otelcol-google`, undone with
    `sudo gpasswd -d otelcol-google adm`. A collector that is already running
    does not get the new group until it is restarted.
-   For JMX apps, the items in [jmx-metrics.md](jmx-metrics.md).

## 2. Stage and validate the config (no service change)

Do not overwrite `/etc/otelcol-google/config.yaml` or any existing staged
config, environment file, or systemd drop-in. Check first and stop if any
target path already exists; choose an unused filename instead (and use that
exact name in all following steps, including cleanup in step 7):

```bash
for path in \
  /etc/otelcol-google/app.yaml \
  /etc/otelcol-google/3p-app.env \
  /etc/systemd/system/otelcol-google.service.d/10-gboc-3p-app.conf; do
  if sudo test -e "$path"; then
    echo "STOP: $path already exists; pick an unused filename instead of overwriting." >&2
  fi
done
```

Stage the config only when the target path does not exist, then validate it:

```bash
if sudo test -e /etc/otelcol-google/app.yaml; then
  echo "STOP: /etc/otelcol-google/app.yaml already exists; pick an unused filename instead of overwriting." >&2
else
  sudo install -o root -g root -m 0644 app.yaml /etc/otelcol-google/app.yaml
  sudo -u otelcol-google /usr/bin/otelcol-google validate --config=/etc/otelcol-google/app.yaml; echo "exit=$?"
fi
```

Stage a root-only environment file made from
[collector.env.example](../examples/collector.env.example) whenever the chosen
config needs **either** required credentials (`postgresql.yaml`, `couchdb.yaml`)
**or** any non-default `${env:...}` override—for example custom Nginx log paths
or stub-status URL (`GBOC_NGINX_ACCESS_LOG`, `GBOC_NGINX_ERROR_LOG`,
`GBOC_NGINX_STATUS_URL`), or custom log paths or endpoints for any other app:

```bash
if sudo test -e /etc/otelcol-google/3p-app.env; then
  echo "STOP: /etc/otelcol-google/3p-app.env already exists; pick an unused filename instead of overwriting." >&2
else
  sudo install -o root -g root -m 0600 3p-app.env /etc/otelcol-google/3p-app.env
fi
```

When validating a config that relies on `${env:...}` values, pass them explicitly
with `sudo --preserve-env=...`. Validation does not contact the application, so
placeholder values are enough for required credentials. Without required
credential variables, validation fails and names what is missing (PostgreSQL:
`missing username`; CouchDB: `no "username" specified in config`), which is the
intended behaviour:

```bash
# Example with optional environment overrides (such as Nginx paths and status URL):
export GBOC_NGINX_ACCESS_LOG=/path/to/access.log GBOC_NGINX_ERROR_LOG=/path/to/error.log GBOC_NGINX_STATUS_URL=http://127.0.0.1:8080/status
sudo --preserve-env=GBOC_NGINX_ACCESS_LOG,GBOC_NGINX_ERROR_LOG,GBOC_NGINX_STATUS_URL -u otelcol-google \
  /usr/bin/otelcol-google validate --config=/etc/otelcol-google/app.yaml; echo "exit=$?"

# Example with required credentials (use placeholders rather than live secrets):
export GBOC_POSTGRESQL_USERNAME=placeholder GBOC_POSTGRESQL_PASSWORD=placeholder
sudo --preserve-env=GBOC_POSTGRESQL_USERNAME,GBOC_POSTGRESQL_PASSWORD -u otelcol-google \
  /usr/bin/otelcol-google validate --config=/etc/otelcol-google/app.yaml; echo "exit=$?"
```

A zero exit code means the build knows every component and accepts the
settings. It is **config validation only**: it does not show that anything is
collected, exported, or shaped like the Ops Agent's output. Only steps 4 and 5
show that.

## 3. Record the starting state and capture the baseline

```bash
date -u +%Y-%m-%dT%H:%M:%SZ
systemctl is-active google-cloud-ops-agent otelcol-google
ls /etc/otelcol-google/ /etc/systemd/system/otelcol-google.service.d/ 2>/dev/null    # note existing files and drop-ins; leave them untouched in step 7
```

With the Ops Agent still running, generate the kinds of lines you care about
(a request, an error, a multiline entry) and save baseline query results using
the commands in "Queries" below: at least 10 minutes of metrics and a log
sample for each log name. Keep the results outside the repository: they contain
project identifiers and log contents.

## 4. Controlled cutover (changes the VM)

Before stopping the Ops Agent, confirm the drop-in path does not already exist
(if it does, stop and substitute an unused drop-in filename below and in step 7):

```bash
if sudo test -e /etc/systemd/system/otelcol-google.service.d/10-gboc-3p-app.conf; then
  echo "STOP: /etc/systemd/system/otelcol-google.service.d/10-gboc-3p-app.conf already exists; pick an unused filename before cutover." >&2
fi
```

Stop the Ops Agent and ensure the drop-in directory exists:

```bash
date -u +%Y-%m-%dT%H:%M:%SZ                                         # cutover time
sudo systemctl stop google-cloud-ops-agent
systemctl list-units 'google-cloud-ops-agent*' --state=active --no-legend    # expect no output

sudo install -d -m 0755 /etc/systemd/system/otelcol-google.service.d
```

Write the drop-in **before** running `daemon-reload` and `start`, choosing the
variant that matches your config:

-   **If the config uses credentials OR any environment overrides** (required
    for `postgresql.yaml` and `couchdb.yaml`, and whenever you override any
    `${env:...:-default}` value—such as `GBOC_NGINX_ACCESS_LOG`,
    `GBOC_NGINX_ERROR_LOG`, or `GBOC_NGINX_STATUS_URL` for `nginx.yaml`, or
    custom log paths/endpoints for other apps), load the staged environment file
    with `EnvironmentFile=`. Without it, missing credentials stop the collector
    from starting and optional overrides are silently ignored in favour of the
    config's built-in defaults:

    ```bash
    if sudo test -e /etc/systemd/system/otelcol-google.service.d/10-gboc-3p-app.conf; then
      echo "STOP: 10-gboc-3p-app.conf already exists; pick an unused filename instead of overwriting." >&2
    elif ! sudo test -f /etc/otelcol-google/3p-app.env; then
      echo "STOP: /etc/otelcol-google/3p-app.env not found; stage it in step 2 first." >&2
    else
      printf '[Service]\nEnvironmentFile=/etc/otelcol-google/3p-app.env\nExecStart=\nExecStart=/usr/bin/otelcol-google --config=/etc/otelcol-google/app.yaml\n' \
        | sudo tee /etc/systemd/system/otelcol-google.service.d/10-gboc-3p-app.conf
    fi
    ```

    Keep the `EnvironmentFile=` path free of spaces and `%`. systemd, not a
    shell, reads the file;
    [collector.env.example](../examples/collector.env.example) lists the few
    value shapes that need quoting. Do not put credentials or temporary
    overrides in the unit's own `/etc/otelcol-google/otelcol-google.conf`: it
    was world-readable (0644) on the validated VM.

-   **Only if the config requires no credentials and uses every built-in
    default unchanged**, omit `EnvironmentFile=`:

    ```bash
    if sudo test -e /etc/systemd/system/otelcol-google.service.d/10-gboc-3p-app.conf; then
      echo "STOP: 10-gboc-3p-app.conf already exists; pick an unused filename instead of overwriting." >&2
    else
      printf '[Service]\nExecStart=\nExecStart=/usr/bin/otelcol-google --config=/etc/otelcol-google/app.yaml\n' \
        | sudo tee /etc/systemd/system/otelcol-google.service.d/10-gboc-3p-app.conf
    fi
    ```

Once the matching drop-in is in place, reload systemd, verify the effective
settings, and start the collector (start only; do not enable):

```bash
sudo systemctl daemon-reload
systemctl show -p ExecStart -p EnvironmentFiles otelcol-google      # must name app.yaml (and 3p-app.env when used)

sudo systemctl start otelcol-google                                 # start only; do not enable
systemctl is-active otelcol-google
sudo journalctl -u otelcol-google --since -2min --no-pager | grep -E 'Everything is ready|error'
```

-   **JMX apps:** once the collector is listening on the OTLP port, start the
    scraper unit as described in [jmx-metrics.md](jmx-metrics.md).
-   **If the collector does not report "Everything is ready"**, or the journal
    shows errors, go straight to step 7.
-   Log files are read from their current end. Generate fresh test lines
    *after* the collector has started.
-   Nothing is collected between stopping the Ops Agent and starting the
    collector. Keep that interval short and note both times.

## 5. Compare with the baseline (read-only)

Wait for at least four collection intervals, then run the queries with a start
time equal to the collector's start. Points and entries from before that time
belong to the Ops Agent.

| Aspect | Compare | Expect |
| --- | --- | --- |
| Metric types | The list of types under the app's prefix | Same set. A type only GBOC reports is a receiver metric the Ops Agent omits; disable it in the receiver. |
| Kind and value type | `metricKind`, `valueType` of each series | Same |
| Metric labels | Keys and values in `metric.labels`, apart from the two instrumentation labels | Same |
| Instrumentation labels | `instrumentation_source`, `instrumentation_version` | Differ for native receivers (known difference); same on the JMX path |
| Monitored resource | `resource.type` and `resource.labels` | Same |
| Descriptor | `unit` and label keys from the descriptor query | Same; unit changes were seen for Cassandra |
| Delivery | End times of consecutive points | One point per collection interval, at least three |
| Cumulative start time | `interval.startTime` | Resets to the collector's (or scraper's) start |
| Metric values | Values under each agent | **Comparable, not equal:** the samples are from different times. Counters should continue from the application's totals. |
| Log name and payload kind | `logName`; `jsonPayload` vs `textPayload` | Same |
| Payload fields | `jsonPayload` field names and JSON types (number vs string) | Same |
| Severity | `severity` of lines of the same kind | Same |
| `httpRequest` | Field names, and values for the same test request | Same |
| Log labels and resource | `labels` keys, `resource.type` | Same apart from the known label pair |
| Loss and duplication | Source lines in a time window vs delivered entries with those timestamps | Each line delivered exactly once |
| Multiline, WARNING/ERROR | Only if such lines occur under both agents | Otherwise report them as untested |

The known differences are listed in
[compatibility-and-limitations.md](compatibility-and-limitations.md). Record
every difference you see, including the expected ones. Also check the
collector's journal for `transform` or export errors.

## 6. Restart behaviour (optional; changes the VM)

```bash
date -u +%Y-%m-%dT%H:%M:%S.%3NZ; sudo systemctl restart otelcol-google; date -u +%Y-%m-%dT%H:%M:%S.%3NZ
```

After four intervals, look at the points on both sides of the restart: the gap
between them, whether every series came back, the cumulative start time, and
whether raw counter values continued or reset. Log lines written while the
collector was down are not collected; see the limitations reference.

## 7. Restoration (changes the VM)

```bash
sudo systemctl stop otel-jmx-scraper-APP 2>/dev/null     # JMX setups only
sudo systemctl stop otelcol-google
# Remove ONLY the drop-in created in step 4 (substitute the alternate filename if you chose one).
sudo rm -f /etc/systemd/system/otelcol-google.service.d/10-gboc-3p-app.conf
sudo systemctl daemon-reload
sudo systemctl start google-cloud-ops-agent
systemctl is-active google-cloud-ops-agent google-cloud-ops-agent-fluent-bit google-cloud-ops-agent-opentelemetry-collector
```

All three Ops Agent units must report `active`. Then clean up **only** the
remaining files and settings created by this procedure, if they were temporary:
remove the staged config (e.g. `/etc/otelcol-google/app.yaml`) and, if you
created it in step 2, the environment file (e.g.
`/etc/otelcol-google/3p-app.env`), using the exact filenames you chose if any
default name already existed; do not remove or alter pre-existing files or
drop-ins noted in step 3. Undo any group membership added in step 1 only if
this procedure added it. Confirm with the user how the VM should be left.

## Queries

**Logs** (Cloud Logging, through the gcloud CLI):

```bash
gcloud logging read \
  'logName="projects/PROJECT_ID/logs/LOG_ID" AND resource.labels.instance_id="INSTANCE_ID" AND timestamp>="2026-01-01T00:00:00Z"' \
  --project PROJECT_ID --format json --limit 50
```

**Metrics** (Cloud Monitoring REST API; the gcloud CLI release that was
checked, 595, has no time-series command):

```bash
TOKEN=$(gcloud auth print-access-token)
BASE=https://monitoring.googleapis.com/v3/projects/PROJECT_ID

# metric types under the app's prefix
curl -sG -H "Authorization: Bearer $TOKEN" "$BASE/metricDescriptors" \
  --data-urlencode 'filter=metric.type = starts_with("workload.googleapis.com/APP.")'

# one type: descriptor (kind, value type, unit, labels), then its points
curl -s -H "Authorization: Bearer $TOKEN" "$BASE/metricDescriptors/workload.googleapis.com/APP.METRIC"
curl -sG -H "Authorization: Bearer $TOKEN" "$BASE/timeSeries" \
  --data-urlencode 'filter=metric.type="workload.googleapis.com/APP.METRIC" AND resource.labels.instance_id="INSTANCE_ID"' \
  --data-urlencode 'interval.startTime=2026-01-01T00:00:00Z' \
  --data-urlencode 'interval.endTime=2026-01-01T00:10:00Z' \
  --data-urlencode 'view=FULL'
```

The token's principal needs `roles/monitoring.viewer`.
`roles/monitoring.metricWriter`, the usual role of a VM's service account, can
read descriptors but is refused (`PERMISSION_DENIED`) on `timeSeries`. Never
print or save the token. Other ways to get one:

-   If `gcloud auth print-access-token` is answered with `UNAUTHENTICATED`, the
    organization restricts the gcloud CLI's own token. Use application-default
    credentials instead: `gcloud auth application-default login`, then
    `TOKEN=$(gcloud auth application-default print-access-token)`, adding
    `-H "x-goog-user-project: PROJECT_ID"` to each request. This path was not
    verified for this skill.
-   On the VM, a token for its service account comes from the metadata server:

    ```bash
    TOKEN=$(curl -s -H 'Metadata-Flavor: Google' \
      http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token \
      | python3 -c 'import json,sys; print(json.load(sys.stdin)["access_token"])')
    ```

-   Or read the same series in Metrics Explorer.

Native receivers label their series with their own `instrumentation_source`,
so Ops Agent and GBOC points for the same metric type are separate series; on
the JMX path they share one series and are told apart by time.
