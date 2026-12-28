# Validation tooling

This directory holds two ways to check a third-party app GBOC config against the
Ops Agent:

1.  **`local_test.py` (offline, logs only):** runs a local `otelcol-google`
    binary on the Ops Agent's own transformation-test fixtures (`input.log` vs
    `output_fluentbit.yaml`). Needs no VM or GCP access.
2.  **`validate.sh` + `compare_cloud.py` (live VM replay, logs + metrics):**
    installs the app and Ops Agent baseline on a **throwaway** Compute Engine
    VM, replaces the Ops Agent with GBOC, replays traffic, and compares what
    both agents sent to Cloud Logging and Cloud Monitoring.

Both cover the apps that have a folder under `apps/`: Apache, Elasticsearch,
MongoDB, MySQL, RabbitMQ and Tomcat. They read each app's config from
`../samples/<app>/<app>-gboc-config.yaml`. IIS on Windows has its own scripts;
see "IIS on Windows" below.

> **Warning:** `validate.sh` installs packages, stops/disables agents, edits
> `/etc/google-cloud-ops-agent/config.yaml` and `/etc/otelcol-google/config.yaml`,
> resets app service state, and deletes GBOC position files under
> `/var/lib/otelcol-google`. **Only run it against a throwaway test VM.**

## 1. Offline log fixture test (`local_test.py`)

### Prerequisites

-   Python 3 with `PyYAML` (`pip install pyyaml` or OS package `python3-yaml`)
-   An `otelcol-google` binary (either built at
    `<repo>/google-built-opentelemetry-collector/otelcol-google`, on `PATH`, or
    passed via `--collector`)
-   A checkout of `github.com/GoogleCloudPlatform/ops-agent` containing
    `transformation_test/testdata/logging_processor-<case>/`

### Usage

```bash
export OPS_AGENT_REPO=/path/to/ops-agent
python3 validation/local_test.py <app> [--config FILE] [--collector BINARY] [--case CASE ...]
```

For example:

```bash
python3 validation/local_test.py tomcat
python3 validation/local_test.py elasticsearch --case elasticsearch-json-ecs
```

For each fixture case, `local_test.py` writes a temporary config that replaces
the `googlecloud` exporter with a `file` exporter, runs `otelcol-google` for
10 s, projects each record through the `googlecloud` exporter's severity and
`httpRequest` rules, and compares every field (including telling dotted keys
apart from nested maps) against `output_fluentbit.yaml`.

Note: the Ops Agent's `output_fluentbit.yaml` fixtures omit the final entry of
multiline inputs (the fixture harness does not flush it); `local_test.py` notes
and tolerates that extra trailing entry when GBOC emits it.

### Results with the current samples

With the PR #659 collector build (0.160.0), `elasticsearch`, `rabbitmq`,
`tomcat` and `iis` report `ALL IDENTICAL`. Three cases report differences:

| Case | Result | What differs |
| --- | --- | --- |
| `apache-error` | 3 of 4 identical | One line has a timestamp without microseconds. The Ops Agent's expected output has no parsed time for it; GBOC parses the time |
| `mongodb` | 1 of 60 identical | For 59 entries the expected output has no parsed time and GBOC has one. Some entries also keep `buildUUID` and `commitTimestamp` as `null` where the expected output has no such fields |
| `mysql-slow` | 0 of 4 identical | The test input has no `Id:` field on the `# User@Host` line, so the MySQL 8 regex in the sample does not match it |

The other `apache` and `mysql` cases (`apache-access`, `mysql-error`,
`mysql-general`) are identical.

## 2. Live VM replay (`validate.sh`)

### Prerequisites

-   A Debian 12 (or Ubuntu 24.04 for MySQL) Compute Engine VM with a service
    account allowed to write logs (`roles/logging.logWriter`) and metrics
    (`roles/monitoring.metricWriter`)
-   `gcloud` authenticated with access to SSH to the VM and to read Cloud
    Logging / Cloud Monitoring time series in the test project
-   If `otelcol-google` is not already installed on the VM, a local build
    directory (`GBOC_BUILD_DIR`, default
    `<repo>/google-built-opentelemetry-collector`) containing `otelcol-google`,
    `otelcol-google.service`, and `otelcol-google.conf`

### Usage

Set the target VM variables:

```bash
export GBOC_TEST_PROJECT=<gcp-project>
export GBOC_TEST_ZONE=<zone>
export GBOC_TEST_VM=<vm-name>
# Optional: extra flags for gcloud compute ssh/scp (e.g. IAP or key file)
# export GBOC_TEST_SSH_FLAGS="--tunnel-through-iap"
```

1.  **Phase 1 — Ops Agent baseline:**

    ```bash
    ./validation/validate.sh <app> baseline
    ```

    Installs the app and Ops Agent (app receivers only), records
    `PHASE1_START=...`, and runs `traffic.sh`. Leave the Ops Agent running for
    at least 5 minutes so several 60 s metric scrapes arrive.

2.  **Phase 2 — GBOC run & compare:**

    ```bash
    ./validation/validate.sh <app> gboc <run-name> [path/to/config.yaml] [--traffic] [--logs-only]
    ```

    Stops the Ops Agent (recording `OPS_AGENT_STOPPED_AT=...`), installs GBOC
    (if needed), clears GBOC read positions so logs are re-read from the start,
    starts GBOC (default config: `samples/<app>/<app>-gboc-config.yaml`),
    optionally re-runs `traffic.sh`, waits for export (`APP_WAIT_SECONDS`), and
    runs `compare_cloud.py`. Outputs are written under
    `${GBOC_TEST_RUN_DIR:-$HOME/gboc-validation/<app>}/`.

3.  **Repeat a comparison later:**

    ```bash
    ./validation/validate.sh <app> compare <run-name> [--logs-only] [--until <UTC-ISO>]
    ```

    Always pass `--until` if a later GBOC run wrote logs/metrics to the same VM
    after `<run-name>`, so windows do not mix.

### Password handling caveat

For apps that require a monitoring user (`elasticsearch`, `mongodb`, `mysql`,
`rabbitmq`), `validate.sh` generates a throwaway alphanumeric password into
`<run-dir>/.app_password` (mode `0600` via `umask 077`, overrideable with
`GBOC_TEST_PASSWORD`). During validation, that password is passed over the
`gcloud compute ssh` command line. **Use a throwaway password only, never a real
credential, and never commit `.app_password`.**

## Reading `compare_cloud.py` output

-   **Exit `0`:** every log entry seen by both agents is identical and every
    metric type's kind, value type, resource type, and label set matches.
-   **Exit `1`:** one or more field differences, missing/extra metric types, or
    label/type mismatches were found (`FIELD DIFFERENCES` / `DIFFERENT` /
    `ONLY Ops Agent` / `ONLY GBOC`).
-   **Unpaired lines:** log lines seen by only one agent (such as new lines
    emitted during `--traffic`, or unparsed lines without timestamps stamped with
    read time) are printed for review (`--show-unpaired 5`) and do **not** fail
    the exit status by themselves.
-   **Metric values:** run `compare_cloud.py` with `--values` to also print a
    summary value per series from each agent (median for gauges, increase per
    minute for counters). The two agents run at different times, so this part
    is for review and does not change the exit status. `validate.sh` does not
    pass this flag.
-   `compare_cloud.py` uses `gcloud`'s bundled Python monitoring client (`gcloud
    info --format='value(basic.python_location)'`), which `validate.sh` selects
    automatically (override with `GBOC_TEST_PYTHON`).

## IIS on Windows

`validate.sh` drives Linux VMs only. For IIS, `windows/iis/` holds the three
PowerShell scripts that were run on the Windows test VM, as administrator:

1.  `1_baseline_ops_agent.ps1` installs IIS and the Ops Agent with its IIS
    receivers and prints `PHASE1_START=...`.
2.  `traffic.ps1 opsagent` sends the test requests.
3.  `2_start_gboc.ps1 iis-gboc-config.yaml` stops the Ops Agent, installs
    `otelcol-google.exe` from the same folder as a Windows service, validates
    the config and starts the collector. It prints `OPS_AGENT_STOPPED_AT=...`
    and `GBOC_STARTING_AT=...`.
4.  `traffic.ps1 gboc` sends the same requests again.

Then run `compare_cloud.py` from a workstation with those three times, `--logs
iis_access` and `--metric-prefix workload.googleapis.com/iis`.

The config is `../samples/iis/iis-gboc-config.yaml`. `local_test.py iis` checks
its log pipeline on Linux; `otelcol-google validate` on Linux rejects the whole
config, because the `iis` metrics receiver only runs on Windows.

## Script status notes

-   `elasticsearch`, `mongodb`, and `rabbitmq` VM scripts are adapted directly
    from the scripts run during VM validation (with cross-app VM cleanup lines
    generalized and host/project identifiers removed).
-   `apache` and `mysql` VM scripts (`1_baseline_ops_agent.sh`,
    `2_start_gboc.sh`) were rewritten to match the common `validate.sh`
    driver contract and have **not yet been re-run on a VM** in that form.
-   `tomcat/vm/2_start_gboc.sh` was updated to install the three-file JMX
    Scraper layout (`jmx-scraper-tomcat.env` mode `0600` and the hardened
    `otel-jmx-scraper-tomcat.service`) and scraper `v1.63.0` with a checksum
    check, as the Tomcat sample does. It has **not yet been re-run end-to-end
    through `validate.sh`**.
-   The IIS scripts are the ones run on the Windows test VM, except the
    event-log check at the end of `2_start_gboc.ps1`, which was changed after
    that run and has **not been re-run**.
-   `validate.sh` itself is a generalized driver consolidating the per-app run
    scripts; verify on a VM when changing an app's config or scripts.

## Adding an app

Create `validation/apps/<app>/` with:

-   `app.env` (`APP_LOGS`, `APP_METRIC_PREFIXES`, `APP_SAMPLE`,
    `APP_EXTRA_FILES`, `APP_NEEDS_PASSWORD`, `APP_WAIT_SECONDS`)
-   `vm/1_baseline_ops_agent.sh` (installs the app + Ops Agent with app
    receivers only, prints `PHASE1_START=<UTC-ISO>`)
-   `vm/2_start_gboc.sh` (stops Ops Agent, prints `OPS_AGENT_STOPPED_AT=...`,
    sets log ACLs/groups, validates config, clears positions, prints
    `GBOC_STARTING_AT=...`, starts GBOC)
-   `vm/traffic.sh` (reproducible exercise traffic covering key log formats and
    metrics)

Optionally add the app's fixture mapping to `APPS` in `local_test.py`.
