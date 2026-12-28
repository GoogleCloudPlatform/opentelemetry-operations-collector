# IIS on Windows

[iis-gboc-config.yaml](iis-gboc-config.yaml) collects IIS telemetry on a Windows
VM in the same shape as the Ops Agent's IIS receivers:

-   **Logs:** the W3C access log, sent as `iis_access`.
-   **Metrics:** `workload.googleapis.com/iis.*`, the Ops Agent's `iis` metrics
    receiver with `receiver_version: 2`.

It follows the same conventions as the other configs in `samples/`: lines marked
`CHANGE ME`, a `file_storage` checkpoint, and the Ops Agent's log labels and
metric scope. See [parity-rules.md](../../references/parity-rules.md).

## What was tested

One Windows Server 2022 Datacenter VM with IIS 10.0, on 2026-12-09. The
collector was a Windows build of
[PR #659](https://github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pull/659)
(version 0.160.0, cross-compiled with `GOOS=windows`), installed as a Windows
service. The Ops Agent ran first with its `iis_access` and `iis` (version 2)
receivers, then GBOC ran with this config, with the same requests sent to IIS in
both runs. The Ops Agent's version was not recorded.

| Item | Result |
| --- | --- |
| Config validation | Passed with the Windows binary on the VM |
| Log entries | 9 from the Ops Agent, 18 from GBOC. 7 entries were seen from both agents and all 7 were identical. 7 GBOC entries had no pair |
| Metric types | 14 from each agent. Kind, value type, resource and labels were the same for all 14 |
| Metric values | 22 series from each agent, sampled at different times. 11 had the same summary value and 11 differed (uptime, thread count, and counters whose rate depends on when the requests were sent) |
| Ops Agent test data | The log pipeline, run on Linux against the Ops Agent's `logging_processor-iis_access` test input, gave 4 of 4 identical entries |

## Known differences and limits

-   **Counter start values.** GBOC's first point for some counters was not
    zero (for example `iis.request.count` with `request=get` started at 7),
    while the Ops Agent's first points were 0. The config uses
    `metric_start_time` with `subtract_initial_point`.
-   **Version 1 metrics are not covered.** By default the Ops Agent on Windows
    also sends `agent.googleapis.com/iis/*` metrics. This config reproduces
    only the version 2 metrics.
-   **Windows only.** `otelcol-google validate` on Linux rejects the config,
    because the `iis` receiver reads Windows performance counters. Validate it
    with a Windows binary.
-   **One site.** The log path is for the default site (`W3SVC1`), with the
    default W3C field set.
-   **Not tested:** more than one site or application pool, a custom W3C field
    set, log rollover, a collector build other than the PR #659 build, and a
    packaged `otelcol-google` install on Windows.
