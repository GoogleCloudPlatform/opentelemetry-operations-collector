#!/usr/bin/env python3
# Copyright 2026 Google LLC
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.
"""Compare what the Ops Agent and GBOC sent to Google Cloud for the same VM.

Logs: GBOC starts with an empty position file, so it re-reads the log lines the Ops Agent already
sent. Each original line therefore shows up twice in Cloud Logging, and the two versions can be
compared field by field. Entries received before --ops-until (or --gboc-start) come from the Ops
Agent, entries received from --gboc-start on come from GBOC. A dotted key and a nested object are
told apart: jsonPayload."service.name" (one key with a dot) is not jsonPayload.service.name.

Metrics: compares the metric types, kinds, value types, monitored resource and label values seen
in the two time windows.

Exit status: 0 when every line seen from both agents is identical and every metric type is the
same, 1 otherwise. Lines only one agent sent are listed for review; they do not change the status.

Run it with the python that gcloud uses (validate.sh does), because the metrics half uses gcloud's
own Monitoring API client:
  "$(gcloud info --format='value(basic.python_location)')" compare_cloud.py \\
      --project P --instance-id ID --since ISO --gboc-start ISO [--ops-until ISO] [--until ISO] \\
      --logs tomcat_system,tomcat_access \\
      --metric-prefix workload.googleapis.com/tomcat,workload.googleapis.com/jvm [--only logs|metrics]
"""
import argparse
import collections
import datetime as dt
import functools
import json
import subprocess
import sys


def gcloud_json(args):
    out = subprocess.run(["gcloud"] + args + ["--format=json"], check=True, capture_output=True, text=True).stdout
    return json.loads(out or "[]")


def norm_entry(e):
    """Keep only what a user sees / queries on in Cloud Logging."""
    return {
        "logName": e.get("logName", "").rsplit("/", 1)[-1],
        "timestamp": e.get("timestamp"),
        "severity": e.get("severity", "DEFAULT"),
        "resource.type": e.get("resource", {}).get("type"),
        "resource.labels": e.get("resource", {}).get("labels", {}),
        "labels": e.get("labels", {}),
        "httpRequest": e.get("httpRequest", {}),
        "jsonPayload": e.get("jsonPayload", {}),
        "textPayload": e.get("textPayload"),
    }


def flatten(d, prefix=""):
    out = {}
    for k, v in d.items():
        name = f'"{k}"' if (prefix.startswith("jsonPayload.") and "." in k) else k   # dotted key -> quoted
        key = f"{prefix}{name}"
        if isinstance(v, dict) and v:
            out.update(flatten(v, key + "."))
        else:
            out[key] = v
    return out


def pair_key(e):
    hr = e.get("httpRequest", {})
    jp = e.get("jsonPayload", {})
    ts = e.get("timestamp") or ""
    msg = hr.get("requestUrl") or jp.get("message") or e.get("textPayload")
    if msg is not None and not isinstance(msg, str):
        msg = json.dumps(msg, sort_keys=True)   # e.g. MongoDB WiredTiger messages are objects
    return (e.get("logName", "").rsplit("/", 1)[-1], ts[:25],   # 0.1 ms: ignores the Ops Agent's 1 microsecond rounding
            msg, json.dumps(jp.get("id")))                     # id: MongoDB message id (None for other apps)


def compare_logs(a):
    names = " OR ".join(f'logName="projects/{a.project}/logs/{n}"' for n in a.logs.split(","))
    flt = (f'resource.type="gce_instance" AND resource.labels.instance_id="{a.instance_id}" '
           f'AND ({names}) AND receiveTimestamp>="{a.since}"')
    if a.ops_until:  # only fetch the two windows we compare
        flt += f' AND (receiveTimestamp<"{a.ops_until}" OR receiveTimestamp>="{a.gboc_start}")'
    if a.until:  # end of the GBOC window (e.g. when another GBOC run followed)
        flt += f' AND receiveTimestamp<"{a.until}"'
    if a.ts_until:  # only lines written before this time (e.g. while the Ops Agent was running)
        flt += f' AND timestamp<"{a.ts_until}"'
    entries = gcloud_json(["logging", "read", flt, f"--project={a.project}", "--limit=20000", "--order=asc"])
    groups = collections.defaultdict(lambda: {"ops": [], "gboc": []})
    for e in entries:
        rt = e.get("receiveTimestamp", "")
        if rt >= a.gboc_start:
            side = "gboc"
        elif rt < (a.ops_until or a.gboc_start):
            side = "ops"
        else:
            continue  # between runs (e.g. an earlier GBOC run): ignore
        groups[pair_key(e)][side].append(e)

    n_ops = sum(len(g["ops"]) for g in groups.values())
    n_gboc = sum(len(g["gboc"]) for g in groups.values())
    print(f"LOGS: {len(entries)} entries ({n_ops} from Ops Agent, {n_gboc} from GBOC)")
    per_log = collections.Counter((k[0], s) for k, g in groups.items() for s in ("ops", "gboc") for _ in g[s])
    for log in sorted({k[0] for k in groups}):
        print(f"  {log}: {per_log[(log, 'ops')]} from Ops Agent, {per_log[(log, 'gboc')]} from GBOC")
    diffs = collections.Counter()
    examples = {}
    paired = same = 0
    only = collections.Counter()
    for key, g in groups.items():
        if g["ops"] and g["gboc"]:
            paired += 1
            fo, fg = flatten(norm_entry(g["ops"][0])), flatten(norm_entry(g["gboc"][0]))
            entry_same = True
            for f in sorted(set(fo) | set(fg)):
                vo, vg = fo.get(f, "<missing>"), fg.get(f, "<missing>")
                if vo != vg:
                    entry_same = False
                    diffs[(key[0], f)] += 1
                    examples.setdefault((key[0], f), (vo, vg, key[2]))
            same += entry_same
        elif g["ops"]:
            only[("only Ops Agent", key[0])] += 1
        else:
            only[("only GBOC", key[0])] += 1

    print(f"  same line seen from both agents: {paired}   identical: {same}   different: {paired - same}")
    for (who, log), n in sorted(only.items()):
        print(f"  {who:15} {log}: {n} lines (no partner from the other agent)")
    if a.show_unpaired:
        for who, mine, other in (("only Ops Agent", "ops", "gboc"), ("only GBOC", "gboc", "ops")):
            for e in [g[mine][0] for g in groups.values() if g[mine] and not g[other]][:a.show_unpaired]:
                body = e.get("textPayload") if e.get("textPayload") is not None else e.get("jsonPayload")
                print(f"    {who}: {e.get('timestamp')}  {str(body)[:170]!r}")
    if diffs:
        print("  FIELD DIFFERENCES (Ops Agent -> GBOC):")
        for (log, f), n in sorted(diffs.items()):
            vo, vg, line = examples[(log, f)]
            print(f"    [{log}] {f}: {json.dumps(vo)} -> {json.dumps(vg)}   ({n} entries, e.g. {str(line)[:60]!r})")
    return paired > 0 and same == paired


@functools.lru_cache(maxsize=None)
def monitoring_client():
    """gcloud's own Monitoring API client (the gcloud CLI has no command that lists time series).
    It uses gcloud's credentials, so it works wherever gcloud does. Run this script with the python
    that gcloud uses: gcloud info --format='value(basic.python_location)'."""
    root = subprocess.run(["gcloud", "info", "--format=value(installation.sdk_root)"],
                          check=True, capture_output=True, text=True).stdout.strip()
    sys.path[:0] = [f"{root}/lib", f"{root}/lib/third_party"]
    from googlecloudsdk.api_lib.util import apis
    return apis.GetClientInstance("monitoring", "v3"), apis.GetMessagesModule("monitoring", "v3")


def labels_of(lv):
    return {p.key: p.value for p in lv.additionalProperties} if lv else {}


def series_by_metric(a, start, end):
    """{metric name: set of (kind, valueType, resource type, sorted metric labels)} for this VM."""
    client, m = monitoring_client()
    D = m.MonitoringProjectsMetricDescriptorsListRequest
    R = m.MonitoringProjectsTimeSeriesListRequest
    out = collections.defaultdict(set)
    for prefix in a.metric_prefix.split(","):
        descs = client.projects_metricDescriptors.List(
            D(name=f"projects/{a.project}", filter=f'metric.type = starts_with("{prefix}")')).metricDescriptors
        for d in descs:  # the API only allows one metric type per timeSeries.list call
            resp = client.projects_timeSeries.List(R(
                name=f"projects/{a.project}", view=R.ViewValueValuesEnum.HEADERS,
                filter=f'metric.type="{d.type}" AND resource.labels.instance_id="{a.instance_id}"',
                interval_startTime=start, interval_endTime=end))
            for s in resp.timeSeries:
                out[d.type.replace("workload.googleapis.com/", "")].add(
                    (str(s.metricKind), str(s.valueType), s.resource.type, tuple(sorted(labels_of(s.metric.labels).items()))))
    return out


def compare_metrics(a):
    until = a.until or dt.datetime.now(dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    ops, gboc = series_by_metric(a, a.since, a.ops_until or a.gboc_start), series_by_metric(a, a.gboc_start, until)
    print(f"METRICS: {len(ops)} metric types from Ops Agent, {len(gboc)} from GBOC")
    all_same = bool(ops)
    for n in sorted(set(ops) | set(gboc)):
        o, g = ops.get(n, set()), gboc.get(n, set())
        status = "same" if o == g else ("ONLY Ops Agent" if not g else ("ONLY GBOC" if not o else "DIFFERENT"))
        all_same &= status == "same"
        kind, vtype, res, labels = sorted(o or g)[0]
        print(f"  {status:14} {n:48} {kind}/{vtype} series={len(o or g)} labels={[k for k, _ in labels]}")
        if status == "DIFFERENT":
            for x in sorted(o - g):
                print(f"      only Ops Agent: {x}")
            for x in sorted(g - o):
                print(f"      only GBOC     : {x}")
    first = sorted(gboc or ops)[0] if (gboc or ops) else None
    sample = next(iter(sorted(gboc.get(first, set()) or ops.get(first, set()))), None) if first else None
    if sample:
        print(f"  example labels on {first}: {dict(sample[3])}  resource={sample[2]}")
    return all_same


def _ts(s):
    s = s.replace("Z", "+00:00")
    if "." in s:
        head, rest = s.split(".", 1)
        digits = "".join(c for c in rest if c.isdigit())
        s = head + "." + digits[:6] + rest[len(digits):]
    return dt.datetime.fromisoformat(s)


def _num(v):
    if v.int64Value is not None:
        return float(v.int64Value)
    if v.doubleValue is not None:
        return float(v.doubleValue)
    return None   # distributions etc. are not compared by value


def points_by_series(a, start, end):
    """{(metric name, sorted labels): (kind, [(end time, start time, value), ...])} for this VM."""
    client, m = monitoring_client()
    D = m.MonitoringProjectsMetricDescriptorsListRequest
    R = m.MonitoringProjectsTimeSeriesListRequest
    out = {}
    for prefix in a.metric_prefix.split(","):
        descs = client.projects_metricDescriptors.List(
            D(name=f"projects/{a.project}", filter=f'metric.type = starts_with("{prefix}")')).metricDescriptors
        for d in descs:
            token = None
            while True:
                resp = client.projects_timeSeries.List(R(
                    name=f"projects/{a.project}", view=R.ViewValueValuesEnum.FULL,
                    filter=f'metric.type="{d.type}" AND resource.labels.instance_id="{a.instance_id}"',
                    interval_startTime=start, interval_endTime=end, pageToken=token))
                for s in resp.timeSeries:
                    key = (d.type.replace("workload.googleapis.com/", ""), tuple(sorted(labels_of(s.metric.labels).items())))
                    pts = [(_ts(p.interval.endTime), _ts(p.interval.startTime) if p.interval.startTime else None, _num(p.value))
                           for p in s.points]
                    kind = str(s.metricKind)
                    old = out.get(key, (kind, []))[1]
                    out[key] = (kind, sorted(old + [p for p in pts if p[2] is not None]))
                token = resp.nextPageToken
                if not token:
                    break
    return out


def _summary(kind, pts):
    """GAUGE: median value. CUMULATIVE: increase per minute over the window (needs 2+ points)."""
    vals = [v for _, _, v in pts]
    if not vals:
        return None
    if kind == "CUMULATIVE":
        if len(pts) < 2:
            return None
        (t0, _, v0), (t1, _, v1) = pts[0], pts[-1]
        mins = (t1 - t0).total_seconds() / 60
        return (v1 - v0) / mins if mins > 0 else None
    vals = sorted(vals)
    mid = len(vals) // 2
    return vals[mid] if len(vals) % 2 else (vals[mid - 1] + vals[mid]) / 2


def compare_values(a):
    """Compares the metric point values of the two runs. The agents ran one after the other, so
    values that change over time can only be close, not equal. Constant values (limits, max/init
    sizes, counts of things that do not change) should be equal."""
    until = a.until or dt.datetime.now(dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    ops = points_by_series(a, a.since, a.ops_until or a.gboc_start)
    gboc = points_by_series(a, a.gboc_start, until)
    tol = a.value_tolerance
    print(f"VALUES: {len(ops)} series from Ops Agent, {len(gboc)} from GBOC "
          f"(GAUGE: median; CUMULATIVE: increase per minute; 'close' = within {tol:.0%})")
    counts = collections.Counter()
    for key in sorted(set(ops) | set(gboc)):
        name, labels = key
        lab = ",".join(f"{k}={v}" for k, v in labels if not k.startswith("instrumentation_")) or "-"
        if key not in ops or key not in gboc:
            counts["unpaired"] += 1
            print(f"  {'unpaired':9} {name:42} {lab[:40]:40} only {'Ops Agent' if key in ops else 'GBOC'}")
            continue
        kind = ops[key][0]
        so, sg = _summary(kind, ops[key][1]), _summary(kind, gboc[key][1])
        first_o = ops[key][1][0] if ops[key][1] else None
        first_g = gboc[key][1][0] if gboc[key][1] else None
        start_note = ""
        if kind == "CUMULATIVE":
            for who, f in (("ops", first_o), ("gboc", first_g)):
                if f:
                    start_note += f" {who}_first={f[2]:g}"
                    start_note += f"@{f[0]:%H:%M:%S}(start {f[1]:%H:%M:%S})" if f[1] is not None else ""
        if so is None or sg is None:
            status = "n/a"
        elif so == sg:
            status = "equal"
        elif max(abs(so), abs(sg)) > 0 and abs(so - sg) / max(abs(so), abs(sg)) <= tol:
            status = "close"
        else:
            status = "differs"
        counts[status] += 1
        fmt = lambda x: "-" if x is None else f"{x:.6g}"
        print(f"  {status:9} {name:42} {lab[:40]:40} {kind[:5]} ops={fmt(so)} gboc={fmt(sg)}"
              f" n={len(ops[key][1])}/{len(gboc[key][1])}{start_note}")
    print("  summary: " + ", ".join(f"{k}={v}" for k, v in sorted(counts.items())))
    return counts["unpaired"] == 0


def main():
    p = argparse.ArgumentParser(description="Compare what the Ops Agent and GBOC sent to Google Cloud for the same VM.")
    p.add_argument("--project", required=True)
    p.add_argument("--instance-id", required=True)
    p.add_argument("--since", required=True, help="when the Ops Agent baseline started (ISO, UTC)")
    p.add_argument("--gboc-start", required=True, help="when GBOC was started (ISO, UTC)")
    p.add_argument("--ops-until", help="when the Ops Agent was stopped, if it was not right before --gboc-start")
    p.add_argument("--until", help="end of the GBOC window (default: now)")
    p.add_argument("--logs", required=True, help="comma-separated log names, e.g. apache_access,apache_error")
    p.add_argument("--metric-prefix", required=True,
                   help="comma-separated metric type prefixes, e.g. workload.googleapis.com/apache")
    p.add_argument("--only", choices=["logs", "metrics"], help="run just one half of the comparison")
    p.add_argument("--ts-until", help="compare only log lines with a timestamp before this (ISO, UTC)")
    p.add_argument("--show-unpaired", type=int, default=0, metavar="N",
                   help="print up to N of the lines that only one agent sent, per agent")
    p.add_argument("--values", action="store_true",
                   help="also compare metric point values (median for gauges, increase per minute for counters)")
    p.add_argument("--value-tolerance", type=float, default=0.10, metavar="F",
                   help="relative difference counted as 'close' in --values (default 0.10)")
    a = p.parse_args()
    ok = True
    if a.only != "metrics":
        ok &= compare_logs(a)
        print()
    if a.only != "logs":
        ok &= compare_metrics(a)
        print()
        if a.values:
            compare_values(a)   # informative: values of different time windows are not expected to be equal
            print()
    print("RESULT: no differences in what both agents sent" if ok else "RESULT: differences found (see above)")
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
