#!/usr/bin/env bash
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

# Replays the validation of a GBOC third-party app config on a Compute Engine test VM: runs the
# Ops Agent with its built-in receivers for the app (baseline), then GBOC with a config for the
# same app, sends the same traffic to the app in both runs, and compares what the two agents sent
# to Cloud Logging and Cloud Monitoring. See README.md in this folder.
set -uo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SKILL_DIR="$(dirname "$HERE")"
REPO_ROOT="$(cd "$SKILL_DIR/../../.." && pwd)"

die() { echo "!! $*" >&2; exit 1; }

usage() {
  cat >&2 <<EOF
Usage:
  validate.sh <app> baseline
      Installs the app and the Ops Agent (app receivers only) on the test VM and sends the traffic.
  validate.sh <app> gboc <name> [config.yaml] [--traffic] [--logs-only]
      Stops the Ops Agent, runs GBOC with the config (default: the app's sample), waits and
      compares with the baseline. <name> is the folder the outputs of this run are kept in.
      --traffic: also send the traffic again while GBOC runs.  --logs-only: skip the metrics.
  validate.sh <app> compare <name> [--logs-only] [--until <UTC time>]
      Repeats the comparison of an earlier GBOC run.

Apps: $(ls "$HERE/apps" | tr '\n' ' ')

Environment:
  GBOC_TEST_PROJECT, GBOC_TEST_ZONE, GBOC_TEST_VM   the test VM (required)
  GBOC_TEST_RUN_DIR     where the outputs are kept (default: ~/gboc-validation/<app>)
  GBOC_TEST_SSH_FLAGS   extra flags for gcloud compute ssh / scp, e.g. --tunnel-through-iap
  GBOC_TEST_PASSWORD    password for the app's monitoring user (default: generated, kept in the run dir)
  GBOC_BUILD_DIR        folder with otelcol-google, otelcol-google.service and otelcol-google.conf,
                        used only when GBOC is not installed on the VM
                        (default: google-built-opentelemetry-collector in this repository)
  GBOC_TEST_PYTHON      python for compare_cloud.py (default: the one gcloud uses)
EOF
  exit 2
}

APP="${1:-}"; PHASE="${2:-}"
[ -n "$APP" ] && [ -n "$PHASE" ] || usage
APP_DIR="$HERE/apps/$APP"
[ -f "$APP_DIR/app.env" ] || die "unknown app '$APP' (apps: $(ls "$HERE/apps" | tr '\n' ' '))"
shift 2

: "${GBOC_TEST_PROJECT:?set GBOC_TEST_PROJECT to the project of the test VM}"
: "${GBOC_TEST_ZONE:?set GBOC_TEST_ZONE to the zone of the test VM}"
: "${GBOC_TEST_VM:?set GBOC_TEST_VM to the name of the test VM}"
VM="$GBOC_TEST_VM"
RUN_DIR="${GBOC_TEST_RUN_DIR:-$HOME/gboc-validation/$APP}"
mkdir -p "$RUN_DIR"
# shellcheck disable=SC2206   # GBOC_TEST_SSH_FLAGS holds several flags
G=(--project="$GBOC_TEST_PROJECT" --zone="$GBOC_TEST_ZONE" --quiet ${GBOC_TEST_SSH_FLAGS:-})

# APP_LOGS, APP_METRIC_PREFIXES, APP_SAMPLE, APP_EXTRA_FILES, APP_NEEDS_PASSWORD, APP_WAIT_SECONDS
# shellcheck source=/dev/null
. "$APP_DIR/app.env"

# Test password for the app's monitoring user (apps that need one). It is passed to the VM on the
# ssh command line: use a throwaway value, never a real password.
PW="-"
if [ "${APP_NEEDS_PASSWORD:-no}" = yes ]; then
  if [ -n "${GBOC_TEST_PASSWORD:-}" ]; then
    PW="$GBOC_TEST_PASSWORD"
  else
    [ -s "$RUN_DIR/.app_password" ] || (umask 077; head -c 24 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c 20 > "$RUN_DIR/.app_password")
    PW="$(cat "$RUN_DIR/.app_password")"
  fi
  [[ "$PW" =~ ^[A-Za-z0-9_-]+$ ]] || die "the test password may only contain letters, digits, _ and -"
fi

# Runs a script on the VM in one ssh connection and drops ssh's own chatter from the output.
remote() {
  gcloud compute ssh "$VM" "${G[@]}" --command="$1" 2>&1 \
    | grep -v -E '^(Warning: Permanently|Existing host keys|External IP|Using private SSH key)'
}

do_baseline() {
  local cmd
  cmd="set -- '$PW'; $(cat "$APP_DIR/vm/1_baseline_ops_agent.sh")
set +e; set -- opsagent '$PW'; $(cat "$APP_DIR/vm/traffic.sh")"
  remote "$cmd" | tee "$RUN_DIR/phase1_output.txt"
  grep -q 'PHASE1_START=' "$RUN_DIR/phase1_output.txt" || die "the baseline did not start (see $RUN_DIR/phase1_output.txt)"
  rm -f "$RUN_DIR/ops_stopped_at.txt"   # a new baseline is a new Ops Agent window
  echo "== Baseline finished at $(date -u +%Y-%m-%dT%H:%M:%SZ)."
  echo "== Let the Ops Agent run for 5 minutes or more (it sends metrics every 60 s), then run: validate.sh $APP gboc <name>"
}

do_compare() {
  local name="" only="" until=""
  while [ $# -gt 0 ]; do
    case "$1" in
      --logs-only) only=yes ;;
      --until) until="${2:-}"; shift ;;
      -*) usage ;;
      *) [ -z "$name" ] && name="$1" || usage ;;
    esac
    shift
  done
  [ -n "$name" ] || usage
  local out="$RUN_DIR/$name"
  [ -f "$RUN_DIR/phase1_output.txt" ] || die "no baseline in $RUN_DIR (run: validate.sh $APP baseline)"
  [ -f "$out/phase2_output.txt" ] || die "no GBOC run named '$name' in $RUN_DIR"
  local since ops_until start id py
  since=$(grep -o 'PHASE1_START=[0-9TZ:-]*' "$RUN_DIR/phase1_output.txt" | tail -n 1 | cut -d= -f2)
  ops_until=$(cat "$RUN_DIR/ops_stopped_at.txt")
  start=$(grep -o 'GBOC_STARTING_AT=[0-9TZ:-]*' "$out/phase2_output.txt" | tail -n 1 | cut -d= -f2)
  id=$(gcloud compute instances describe "$VM" --project="$GBOC_TEST_PROJECT" --zone="$GBOC_TEST_ZONE" --format='value(id)') \
    || die "cannot describe the VM $VM"
  py="${GBOC_TEST_PYTHON:-$(gcloud info --format='value(basic.python_location)' 2>/dev/null)}"
  [ -n "$py" ] && [ -x "$py" ] || py=python3
  echo "== Ops Agent window: $since .. $ops_until   GBOC started: $start"
  local args=(--project "$GBOC_TEST_PROJECT" --instance-id "$id" --since "$since" --ops-until "$ops_until"
              --gboc-start "$start" --logs "$APP_LOGS" --metric-prefix "$APP_METRIC_PREFIXES" --show-unpaired 5)
  [ -n "$only" ] && args+=(--only logs)
  [ -n "$until" ] && args+=(--until "$until")
  "$py" "$HERE/compare_cloud.py" "${args[@]}" 2>&1 | tee "$out/compare.txt"
  return "${PIPESTATUS[0]}"
}

do_gboc() {
  local name="" cfg="" traffic="" only=""
  while [ $# -gt 0 ]; do
    case "$1" in
      --traffic) traffic=yes ;;
      --logs-only) only=--logs-only ;;
      -*) usage ;;
      *) if [ -z "$name" ]; then name="$1"; elif [ -z "$cfg" ]; then cfg="$1"; else usage; fi ;;
    esac
    shift
  done
  [ -n "$name" ] || usage
  cfg="${cfg:-$SKILL_DIR/samples/$APP_SAMPLE}"
  [ -f "$cfg" ] || die "config not found: $cfg"
  [ -f "$RUN_DIR/phase1_output.txt" ] || die "no baseline in $RUN_DIR (run: validate.sh $APP baseline)"
  local out="$RUN_DIR/$name"
  mkdir -p "$out"

  # Files for the VM: the config, the app's extra files and, if GBOC is not installed there, the build.
  local files=("$cfg") f build
  for f in ${APP_EXTRA_FILES:-}; do files+=("$SKILL_DIR/samples/$f"); done
  if ! gcloud compute ssh "$VM" "${G[@]}" --command='test -x /usr/bin/otelcol-google' >/dev/null 2>&1; then
    build="${GBOC_BUILD_DIR:-$REPO_ROOT/google-built-opentelemetry-collector}"
    for f in otelcol-google otelcol-google.service otelcol-google.conf; do
      [ -f "$build/$f" ] || die "GBOC is not installed on $VM and $build/$f does not exist (build GBOC or set GBOC_BUILD_DIR)"
      files+=("$build/$f")
    done
    echo "== GBOC is not installed on $VM: copying the build from $build"
  fi
  gcloud compute scp "${G[@]}" "${files[@]}" "$VM:~" >/dev/null 2>&1 || die "copying files to $VM failed"

  local cmd
  cmd="set -- '$(basename "$cfg")' '$PW'; $(cat "$HERE/vm/install_gboc.sh")
$(cat "$APP_DIR/vm/2_start_gboc.sh")"
  [ -n "$traffic" ] && cmd="$cmd
set +e; set -- gboc '$PW'; $(cat "$APP_DIR/vm/traffic.sh")"
  remote "$cmd" | tee "$out/phase2_output.txt"
  grep -q 'GBOC_STARTING_AT=' "$out/phase2_output.txt" || die "GBOC was not started (see $out/phase2_output.txt)"
  # The first GBOC run after a baseline marks the end of the Ops Agent window.
  [ -s "$RUN_DIR/ops_stopped_at.txt" ] \
    || grep -o 'OPS_AGENT_STOPPED_AT=[0-9TZ:-]*' "$out/phase2_output.txt" | cut -d= -f2 > "$RUN_DIR/ops_stopped_at.txt"

  echo "== waiting ${APP_WAIT_SECONDS:-180} s for GBOC to send everything (and a few rounds of metrics)"
  sleep "${APP_WAIT_SECONDS:-180}"
  # shellcheck disable=SC2086   # $only is one flag or nothing
  do_compare "$name" $only
}

case "$PHASE" in
  baseline) do_baseline ;;
  gboc) do_gboc "$@" ;;
  compare) do_compare "$@" ;;
  *) usage ;;
esac
