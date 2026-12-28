#!/bin/bash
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

# Phase 2 on the test VM: stop the Ops Agent and run GBOC with a Tomcat config. If the config
# has the otlp/tomcat_jmx receiver, also runs the OpenTelemetry JMX Metric Scraper (Tomcat metrics
# over OTLP gRPC) using a root-owned 0600 env file and a hardened systemd unit; otherwise the
# scraper is stopped.
# Usage: 2_start_gboc.sh <config-file-in-home-dir>
#        (~ also holds jmx-scraper-tomcat.env and otel-jmx-scraper-tomcat.service)
set -euo pipefail
CFG="${1:?usage: 2_start_gboc.sh <config.yaml>}"
JAR=/opt/otel/opentelemetry-jmx-scraper.jar
JAR_URL=https://github.com/open-telemetry/opentelemetry-java-contrib/releases/download/v1.63.0/opentelemetry-jmx-scraper.jar
JAR_SHA256=99c61b1f4ac58c918b0042e761356e7040a675b4cee920cccf3fa9e763ce0369
UNIT=otel-jmx-scraper-tomcat.service

echo "== Stopping the Ops Agent"
sudo systemctl stop google-cloud-ops-agent google-cloud-ops-agent-opentelemetry-collector google-cloud-ops-agent-fluent-bit 2>/dev/null || true
sudo systemctl disable google-cloud-ops-agent 2>/dev/null || true
echo "OPS_AGENT_STOPPED_AT=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
sudo systemctl stop "$UNIT" otel-jmx-scraper otelcol-google 2>/dev/null || true
sleep 10   # let anything the Ops Agent was still sending arrive first

echo "== Can the otelcol-google user read the Tomcat logs?"
sudo usermod -a -G adm otelcol-google
for f in $(sudo sh -c 'ls /var/log/tomcat10/catalina.*.log /var/log/tomcat10/localhost_access_log*.txt 2>/dev/null'); do
  sudo -u otelcol-google test -r "$f" && echo "   yes: $f" || echo "   NO:  $f"
done

sudo install -m 0644 ~/"$CFG" /etc/otelcol-google/config.yaml
/usr/bin/otelcol-google validate --config=/etc/otelcol-google/config.yaml && echo "== config valid: $CFG"
sudo rm -rf /var/lib/otelcol-google/tomcat   # TEST ONLY: forget read positions -> the logs are read again from the start
echo "GBOC_STARTING_AT=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
sudo systemctl enable otelcol-google >/dev/null 2>&1
sudo systemctl start otelcol-google

if grep -q 'otlp/tomcat_jmx' ~/"$CFG"; then
  echo "== Starting the OpenTelemetry JMX Scraper (Tomcat metrics -> GBOC over OTLP)"
  if [ ! -s "$JAR" ]; then
    curl -fsSL -o /tmp/opentelemetry-jmx-scraper.jar "$JAR_URL"
    echo "$JAR_SHA256  /tmp/opentelemetry-jmx-scraper.jar" | sha256sum -c -
    sudo install -d -o root -g root -m 0755 /opt/otel
    sudo install -o root -g root -m 0644 /tmp/opentelemetry-jmx-scraper.jar "$JAR"
  fi
  sudo install -d -o root -g root -m 0755 /etc/otel
  sudo install -o root -g root -m 0600 ~/jmx-scraper-tomcat.env /etc/otel/jmx-scraper-tomcat.env
  sudo install -o root -g root -m 0644 ~/otel-jmx-scraper-tomcat.service "/etc/systemd/system/$UNIT"
  sudo systemctl daemon-reload
  sudo systemctl enable "$UNIT" >/dev/null 2>&1
  sudo systemctl restart "$UNIT"
else
  sudo systemctl disable --now "$UNIT" >/dev/null 2>&1 || true
fi
sleep 20
echo "== GBOC status: $(systemctl is-active otelcol-google)   JMX Scraper: $(systemctl is-active "$UNIT" 2>/dev/null || true)"
sudo journalctl -u otelcol-google --no-pager --since "-45s" | grep -E '(warn|error)' | grep -v -E 'alias is deprecated' | cut -c1-230 | head -8 || true
sudo journalctl -u "$UNIT" --no-pager --since "-45s" | grep -i -E '(warn|error|exception)' | cut -c1-230 | head -5 || true
