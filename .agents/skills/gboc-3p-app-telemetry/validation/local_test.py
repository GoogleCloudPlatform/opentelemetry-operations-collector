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
"""Offline check of a GBOC third-party app config against the Ops Agent's own test data.

The ops-agent repository has transformation tests for its log processors: an input log and the
exact entries the Ops Agent sends to Cloud Logging for it
(transformation_test/testdata/logging_processor-<case>/input.log and output_fluentbit.yaml).
This script runs otelcol-google with a local copy of the config on the same input (a file exporter
instead of Google Cloud, only the log pipeline of that receiver), turns every log record into what
Cloud Logging would store (the googlecloud exporter's rules for severity and httpRequest) and
compares it, entry by entry, with what the Ops Agent sends: jsonPayload (a dotted key and a nested
object are told apart), httpRequest, severity, timestamp and labels.

It needs no VM, no Google Cloud access and no installed app. It does not cover metrics.
Needs: PyYAML, an otelcol-google binary and a checkout of github.com/GoogleCloudPlatform/ops-agent.

Usage: local_test.py <app> [--config FILE] [--collector BINARY] [--ops-agent-repo DIR] [--case CASE ...]
"""
import argparse
import concurrent.futures
import datetime as dt
import json
import os
import pathlib
import shutil
import subprocess
import sys
import tempfile
import time

import yaml

HERE = pathlib.Path(__file__).resolve().parent
SKILL = HERE.parent
REPO = SKILL.parents[2]   # <repo>/.agents/skills/<skill>

# app -> {Ops Agent test case: (receiver in the config, after the "/", file name that receiver reads)}
APPS = {
    "apache": {"apache-access": ("apache_access", "access.log"),
               "apache-error": ("apache_error", "error.log")},
    "elasticsearch": {"elasticsearch-json": ("elasticsearch_json", "elasticsearch_server.json"),
                      "elasticsearch-json-ecs": ("elasticsearch_json", "elasticsearch_server.json"),
                      "elasticsearch-gc": ("elasticsearch_gc", "gc.log")},
    "mongodb": {"mongodb": ("mongodb", "mongod.log")},
    "mysql": {"mysql-error": ("mysql_error", "error.log"),
              "mysql-general": ("mysql_general", "general.log"),
              "mysql-slow": ("mysql_slow", "slow.log")},
    "rabbitmq": {"rabbitmq": ("rabbitmq", "rabbit@test-host.log")},
    "tomcat": {"tomcat-system": ("tomcat_system", "catalina.2025-07-21.log"),
               "tomcat-access": ("tomcat_access", "localhost_access_log.2025-07-21.txt")},
    "iis": {"iis_access": ("iis_access", "u_ex220310.log")},
}

# googlecloud exporter: severity text -> OTel number (otelSeverityForText) -> Cloud Logging severity
TEXT_TO_NUM = {"trace": 1, "debug": 5, "info": 9, "notice": 11, "warn": 13, "warning": 13,
               "error": 17, "critical": 21, "fatal": 21, "default": 0}
NUM_TO_CL = [0] + [100] * 8 + [200] * 2 + [300] * 2 + [400] * 4 + [500] * 4 + [600] * 2 + [700, 800]
HTTP_NUMBERS = ("responseSize", "requestSize", "status", "cacheFillBytes")


def make_local_config(src, fixture, short, fname, workdir):
    workdir.mkdir(parents=True, exist_ok=True)
    logfile = workdir / fname
    shutil.copyfile(fixture / "input.log", logfile)
    cfg = yaml.safe_load(src.read_text())
    receiver = next(k for k in cfg["receivers"] if k.split("/")[-1] == short)   # file_log/x or filelog/x
    cfg["receivers"] = {receiver: cfg["receivers"][receiver]}
    cfg["receivers"][receiver]["include"] = [str(logfile)]
    cfg["receivers"][receiver]["start_at"] = "beginning"
    storage = workdir / "storage"
    shutil.rmtree(storage, ignore_errors=True)
    if "file_storage" in (cfg.get("extensions") or {}):
        cfg["extensions"]["file_storage"]["directory"] = str(storage)
    out = workdir / "out.json"
    if out.exists():
        out.unlink()
    cfg["exporters"] = {"file/local": {"path": str(out)}}
    pipes = {k: v for k, v in cfg["service"]["pipelines"].items() if v["receivers"] == [receiver]}
    for p in pipes.values():
        p["exporters"] = ["file/local"]
    cfg["service"]["pipelines"] = pipes
    cfg["service"]["telemetry"] = {"metrics": {"level": "none"}}   # no :8888 server (cases run in parallel)
    dst = workdir / "local-config.yaml"
    dst.write_text(yaml.safe_dump(cfg, sort_keys=False, width=1000))
    return dst, out


def run_collector(binary, cfg, workdir):
    log = workdir / "collector.log"
    with open(log, "w") as f:
        p = subprocess.Popen([str(binary), f"--config={cfg}"], stdout=f, stderr=subprocess.STDOUT,
                             env={"PATH": "/usr/bin:/bin"})
        time.sleep(10)
        p.terminate()
        p.wait(timeout=20)
    return [l for l in log.read_text().splitlines()
            if ("\terror\t" in l or "\twarn\t" in l) and "alias is deprecated" not in l
            and "resourcedetection" not in l.lower() and "resource_detection" not in l.lower()]


def val(v):
    if "stringValue" in v: return v["stringValue"]
    if "intValue" in v: return int(v["intValue"])
    if "doubleValue" in v: return v["doubleValue"]
    if "boolValue" in v: return v["boolValue"]
    if "arrayValue" in v: return [val(x) for x in v["arrayValue"].get("values", [])]
    if "kvlistValue" in v: return {kv["key"]: val(kv["value"]) for kv in v["kvlistValue"].get("values", [])}
    return None


def num(x):
    """Cloud Logging stores JSON numbers as doubles."""
    if isinstance(x, bool): return x
    if isinstance(x, (int, float)): return float(x)
    if isinstance(x, dict): return {k: num(v) for k, v in x.items()}
    if isinstance(x, list): return [num(v) for v in x]
    return x


def to_ns(ts):
    if ts is None or ts == "now": return None   # "now": no event time parsed -> Cloud Logging uses the receive time
    if isinstance(ts, dt.datetime):
        ts = ts.replace(tzinfo=ts.tzinfo or dt.timezone.utc)
        return int(ts.replace(microsecond=0).timestamp()) * 10**9 + ts.microsecond * 1000
    s = str(ts).replace("Z", "+00:00")
    frac = ""
    if "." in s:
        head, rest = s.split(".", 1)
        digits = "".join(c for c in rest if c.isdigit())
        tz = rest[len(digits):]
        frac, s = digits, head + tz
    base = dt.datetime.fromisoformat(s)
    return int(base.timestamp()) * 10**9 + int((frac + "000000000")[:9])


def norm_http(h, from_collector=False):
    """httpRequest the way Cloud Logging shows it: sizes and status as numbers, and no fields that
    only have their default value (0, "" or false)."""
    if h is None:
        return None
    out = {}
    for k, v in h.items():
        if k in HTTP_NUMBERS and isinstance(v, str):
            try:
                v = float(int(v))
            except ValueError:
                if from_collector:
                    return None   # the googlecloud exporter drops an httpRequest it cannot parse
        elif isinstance(v, (int, float)) and not isinstance(v, bool):
            v = float(v)
        if v in (0.0, "", False, None):
            continue
        out[k] = v
    return json.dumps(out, sort_keys=True) if out else None   # all-default httpRequest = no httpRequest


def ours(out):
    entries = []
    if not out.exists():
        return entries
    for line in out.read_text().splitlines():
        for rl in json.loads(line).get("resourceLogs", []):
            for sl in rl.get("scopeLogs", []):
                for r in sl.get("logRecords", []):
                    a = {x["key"]: val(x["value"]) for x in r.get("attributes", [])}
                    body = val(r.get("body", {}))
                    n = int(r.get("severityNumber") or 0) if isinstance(r.get("severityNumber"), int) else 0
                    if not n and r.get("severityText"):
                        n = TEXT_TO_NUM.get(r["severityText"].lower(), 0)
                    entries.append({
                        "logName": a.pop("gcp.log_name", None),
                        "httpRequest": norm_http(a.pop("gcp.http_request", None), from_collector=True),
                        "jsonPayload": num(body) if isinstance(body, dict) else None,
                        "textPayload": body if isinstance(body, str) else None,
                        "severity": NUM_TO_CL[min(n, 24)] or None,
                        "timestamp": int(r["timeUnixNano"]) if int(r.get("timeUnixNano", 0) or 0) else None,
                        "labels": a,
                    })
    return entries


def expected(fixture):
    d = yaml.safe_load((fixture / "output_fluentbit.yaml").read_text())
    entries = []
    for blk in d:
        for e in blk.get("entries", []):
            entries.append({
                "httpRequest": norm_http(e.get("httpRequest")),
                "jsonPayload": num(e.get("jsonPayload")),
                "textPayload": e.get("textPayload"),
                "severity": (int(e["severity"]) or None) if e.get("severity") is not None else None,   # 0 = DEFAULT = none
                "timestamp": to_ns(e.get("timestamp")),
                "labels": e.get("labels", {}),
            })
    return entries


def flat(d, path=()):
    out = {}
    for k, v in (d or {}).items():
        if isinstance(v, dict) and v:
            out.update(flat(v, path + (k,)))
        else:
            out[path + (k,)] = v
    return out


def show(path):
    return ".".join(f'"{k}"' if "." in k else k for k in path)   # a dotted key is shown quoted


def message_of(e):
    p = e["jsonPayload"]
    return p.get("message") if isinstance(p, dict) and "message" in p else e["textPayload"]


def match(got, want):
    """Pairs each Ops Agent entry with a GBOC entry: same message and time first, then same message,
    then same message apart from surrounding whitespace, then the next free one. (GBOC can emit an
    entry from another operator branch slightly out of order; Cloud Logging does not care.)"""
    free, pairs = list(got), []
    for w in want:
        m = message_of(w)
        tiers = ([g for g in free if message_of(g) == m and g["timestamp"] == w["timestamp"]],
                 [g for g in free if message_of(g) == m],
                 [g for g in free if str(message_of(g)).strip() == str(m).strip()],
                 [g for g in free if m and str(m) in str(message_of(g))],   # GBOC kept the raw (unparsed) text
                 free[:1])
        g = next((t[0] for t in tiers if t), None)
        if g is not None:
            free.remove(g)
        pairs.append((g, w))
    return pairs, free


def is_last_entry_of_input(e, input_text):
    m = message_of(e)
    if not (isinstance(m, str) and bool(m.strip())):
        return False
    stripped = input_text.rstrip()
    if stripped.endswith(m.strip()):
        return True
    last_line = stripped.splitlines()[-1] if stripped else ""
    return last_line.lstrip().startswith("{") and m.strip() in last_line


def compare(case, got, want, input_text):
    print(f"== {case}: GBOC {len(got)} entries, Ops Agent {len(want)} entries")
    same, ok = 0, True
    pairs, extra = match(got, want)
    for i, (g, w) in enumerate(pairs):
        if g is None:
            ok = False
            print(f"  only Ops Agent: {json.dumps(w['jsonPayload'] or w['textPayload'])[:200]}")
            continue
        diffs = []
        fg, fw = flat(g["jsonPayload"]), flat(w["jsonPayload"])
        for k in sorted(set(fg) | set(fw), key=str):
            if fg.get(k, "<missing>") != fw.get(k, "<missing>"):
                diffs.append(f"jsonPayload.{show(k)}: Ops Agent {json.dumps(fw.get(k, '<missing>'))} / GBOC {json.dumps(fg.get(k, '<missing>'))}")
        for field in ("textPayload", "httpRequest", "severity", "timestamp"):
            if g[field] != w[field]:
                diffs.append(f"{field}: Ops Agent {w[field]!r} / GBOC {g[field]!r}")
        lg, lw = dict(g["labels"]), dict(w["labels"])
        if "compute.googleapis.com/resource_name" in lg and "compute.googleapis.com/resource_name" in lw:
            lg["compute.googleapis.com/resource_name"] = lw["compute.googleapis.com/resource_name"]  # local hostname
        if lg != lw:
            diffs.append(f"labels: Ops Agent {lw} / GBOC {lg}")
        if diffs:
            ok = False
            print(f"  entry {i + 1} ({str(message_of(w))[:50]!r}):")
            for d in diffs:
                print("     ", d[:300])
        else:
            same += 1
    for e in extra:
        if is_last_entry_of_input(e, input_text):
            # The Ops Agent's expected output leaves out the last entry of a multi-line input
            # (its test harness does not flush it), so GBOC has one entry more there.
            print("  note: GBOC also sent the last entry of the input, which the Ops Agent's test data leaves out")
        else:
            ok = False
            print(f"  only GBOC: {json.dumps(e['jsonPayload'] or e['textPayload'])[:200]}")
    print(f"   -> identical: {same}/{len(want)}")
    return ok


def find_collector(arg):
    candidates = [arg,
                  os.environ.get("GBOC_BUILD_DIR") and os.path.join(os.environ["GBOC_BUILD_DIR"], "otelcol-google"),
                  REPO / "google-built-opentelemetry-collector" / "otelcol-google",
                  shutil.which("otelcol-google")]
    for c in candidates:
        if c and pathlib.Path(c).is_file():
            return pathlib.Path(c).resolve()
    sys.exit("otelcol-google not found: build GBOC (make build in google-built-opentelemetry-collector) or pass --collector")


def main():
    p = argparse.ArgumentParser(description="Offline check of a GBOC third-party app config against the Ops Agent's test data.")
    p.add_argument("app", choices=sorted(APPS))
    p.add_argument("--config", help="config to check (default: the app's sample)")
    p.add_argument("--collector", help="otelcol-google binary (default: this repository's build, then PATH)")
    p.add_argument("--ops-agent-repo", default=os.environ.get("OPS_AGENT_REPO"),
                   help="checkout of github.com/GoogleCloudPlatform/ops-agent (default: $OPS_AGENT_REPO)")
    p.add_argument("--case", action="append", help="run only this Ops Agent test case (can be repeated)")
    p.add_argument("--work-dir", help="where to keep the local configs and collector output (default: a temp folder)")
    a = p.parse_args()

    src = pathlib.Path(a.config or SKILL / "samples" / a.app / f"{a.app}-gboc-config.yaml").resolve()
    binary = find_collector(a.collector)
    if not a.ops_agent_repo:
        sys.exit("pass --ops-agent-repo (or set OPS_AGENT_REPO): a checkout of github.com/GoogleCloudPlatform/ops-agent")
    testdata = pathlib.Path(a.ops_agent_repo).expanduser() / "transformation_test" / "testdata"
    cases = a.case or list(APPS[a.app])
    work = pathlib.Path(a.work_dir or tempfile.mkdtemp(prefix=f"gboc-local-test-{a.app}-"))

    def run_case(case):
        short, fname = APPS[a.app][case]
        fixture = testdata / f"logging_processor-{case}"
        cfg, out = make_local_config(src, fixture, short, fname, work / case)
        problems = run_collector(binary, cfg, work / case)
        return case, problems, ours(out), expected(fixture), (fixture / "input.log").read_text()

    with concurrent.futures.ThreadPoolExecutor() as ex:
        results = list(ex.map(run_case, cases))
    ok = True
    for case, problems, got, want, input_text in results:
        for l in problems[:5]:
            print("  ! collector:", l[:300])
        ok &= compare(case, got, want, input_text)
    print("ALL IDENTICAL" if ok else "DIFFERENCES FOUND")
    print(f"(config: {src}; details in {work})")
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
