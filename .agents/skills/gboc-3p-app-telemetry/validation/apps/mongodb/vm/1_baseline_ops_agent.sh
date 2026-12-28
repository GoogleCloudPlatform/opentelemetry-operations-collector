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

# Phase 1 (baseline) on the test VM: MongoDB 8.0 + the Ops Agent with its MongoDB receivers
# (MongoDB section of the public Ops Agent docs). Works on Debian 12 and Ubuntu 24.04.
# NOTE: MongoDB 8.0 does not start on Linux kernel 6.19 or newer: use an image with an older
# kernel (validated on Debian 12, kernel 6.1).
# Usage: 1_baseline_ops_agent.sh <password-for-mongodb-user-otel>
set -euo pipefail
PW="${1:?usage: 1_baseline_ops_agent.sh <password>}"

echo "== Stopping GBOC (if a previous run left it on) so only the Ops Agent runs"
sudo systemctl stop otelcol-google 2>/dev/null || true

if ! command -v mongod >/dev/null; then
  echo "== Installing MongoDB 8.0"
  . /etc/os-release
  if [ "$ID" = debian ]; then
    REPO="deb [ signed-by=/usr/share/keyrings/mongodb-server-8.0.gpg ] http://repo.mongodb.org/apt/debian ${VERSION_CODENAME}/mongodb-org/8.0 main"
  else
    REPO="deb [ arch=amd64,arm64 signed-by=/usr/share/keyrings/mongodb-server-8.0.gpg ] https://repo.mongodb.org/apt/ubuntu ${VERSION_CODENAME}/mongodb-org/8.0 multiverse"
  fi
  sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -qq gnupg curl >/dev/null
  curl -fsSL https://www.mongodb.org/static/pgp/server-8.0.asc | sudo gpg --dearmor --yes -o /usr/share/keyrings/mongodb-server-8.0.gpg
  echo "$REPO" | sudo tee /etc/apt/sources.list.d/mongodb-org-8.0.list >/dev/null
  sudo apt-get update -qq
  sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -qq mongodb-org >/dev/null
fi
sudo systemctl enable --now mongod
for i in $(seq 1 30); do mongosh --quiet --eval 'db.runCommand({ping:1}).ok' >/dev/null 2>&1 && break; sleep 2; done
if ! systemctl is-active --quiet mongod; then
  echo "!! mongod did not start:"; sudo journalctl -u mongod --no-pager -n 5 | cut -c1-250; exit 1
fi
echo "== MongoDB $(mongod --version | awk '/db version/{print $3}') on kernel $(uname -r)"

# Monitoring user for the metrics receiver (clusterMonitor role, as in the public docs) + demo data
mongosh --quiet admin --eval "if (db.getUser('otel')) db.changeUserPassword('otel', '${PW}'); else db.createUser({user:'otel', pwd:'${PW}', roles:[{role:'clusterMonitor', db:'admin'}]})" >/dev/null
mongosh --quiet demo --eval "db.items.drop(); db.items.insertMany([{_id:1,name:'apple'},{_id:2,name:'banana'},{_id:3,name:'cherry'}])" >/dev/null
echo "== MongoDB log files:"
sudo ls -la /var/log/mongodb/

sudo tee /etc/google-cloud-ops-agent/config.yaml >/dev/null <<EOF
logging:
  receivers:
    mongodb:
      type: mongodb
  service:
    pipelines:
      mongodb:
        receivers: [mongodb]
metrics:
  receivers:
    mongodb:
      type: mongodb
      insecure: true
      endpoint: localhost:27017
      username: otel
      password: ${PW}
  service:
    pipelines:
      mongodb:
        receivers: [mongodb]
EOF
sudo systemctl enable google-cloud-ops-agent >/dev/null 2>&1
echo "PHASE1_START=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
sudo systemctl restart google-cloud-ops-agent
sleep 20
echo "== Ops Agent $(dpkg -s google-cloud-ops-agent | awk '/^Version/{print $2}'):"
systemctl is-active google-cloud-ops-agent-opentelemetry-collector google-cloud-ops-agent-fluent-bit || true
