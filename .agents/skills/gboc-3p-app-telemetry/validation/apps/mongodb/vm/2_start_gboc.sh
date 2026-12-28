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

# Phase 2 on the test VM: stop the Ops Agent and run GBOC with a MongoDB config.
# Usage: 2_start_gboc.sh <config-file-in-home-dir> <mongodb-password>
set -euo pipefail
CFG="${1:?usage: 2_start_gboc.sh <config.yaml> <password>}"; PW="${2:?password}"

echo "== Stopping the Ops Agent"
sudo systemctl stop google-cloud-ops-agent google-cloud-ops-agent-opentelemetry-collector google-cloud-ops-agent-fluent-bit 2>/dev/null || true
sudo systemctl disable google-cloud-ops-agent 2>/dev/null || true
echo "OPS_AGENT_STOPPED_AT=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
sudo systemctl stop otelcol-google 2>/dev/null || true
sleep 10

echo "== Can the otelcol-google user read the MongoDB log?"
sudo usermod -a -G mongodb otelcol-google
if ! sudo -u otelcol-google test -r /var/log/mongodb/mongod.log; then
  echo "   no -> read access with an ACL (default ACL too, so rotated/new files stay readable)"
  command -v setfacl >/dev/null || sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -qq acl >/dev/null
  sudo setfacl -m u:otelcol-google:rx /var/log/mongodb
  sudo setfacl -d -m u:otelcol-google:r /var/log/mongodb
  sudo sh -c 'setfacl -m u:otelcol-google:r /var/log/mongodb/mongod.log*'
fi
sudo -u otelcol-google test -r /var/log/mongodb/mongod.log && echo "   yes: /var/log/mongodb/mongod.log" || echo "   NO: still not readable"

sudo install -m 0644 ~/"$CFG" /etc/otelcol-google/config.yaml
sudo chown root:otelcol-google /etc/otelcol-google/otelcol-google.conf && sudo chmod 0640 /etc/otelcol-google/otelcol-google.conf   # holds the password
sudo sed -i '/^MONGODB_PASSWORD=/d' /etc/otelcol-google/otelcol-google.conf
echo "MONGODB_PASSWORD=${PW}" | sudo tee -a /etc/otelcol-google/otelcol-google.conf >/dev/null
MONGODB_PASSWORD="$PW" /usr/bin/otelcol-google validate --config=/etc/otelcol-google/config.yaml && echo "== config valid: $CFG"
sudo sh -c 'rm -rf /var/lib/otelcol-google/mongodb'   # TEST ONLY: forget MongoDB read positions -> whole log is read again
echo "GBOC_STARTING_AT=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
sudo systemctl enable otelcol-google >/dev/null 2>&1
sudo systemctl start otelcol-google
sleep 20
echo "== GBOC status: $(systemctl is-active otelcol-google)"
sudo journalctl -u otelcol-google --no-pager --since "-30s" | grep -E '(warn|error)' | grep -v -E 'alias is deprecated' | cut -c1-230 | head -8 || true
