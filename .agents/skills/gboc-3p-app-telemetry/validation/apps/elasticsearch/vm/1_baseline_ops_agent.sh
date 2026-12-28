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

# Phase 1 (baseline) on the test VM: Elasticsearch 9.x + the Ops Agent with its Elasticsearch
# receivers. Same setup as the Ops Agent's own "elasticsearch9" integration test: security on,
# https://localhost:9200, user "elastic" (its password is set with bootstrap.password).
# Also creates the "demo" index with slow logs switched on, so the traffic gives slow-log lines.
# Usage: 1_baseline_ops_agent.sh <password-for-user-elastic>
set -euo pipefail
PW="${1:?usage: 1_baseline_ops_agent.sh <password>}"
U=https://localhost:9200
E() { curl -sk -u "elastic:${PW}" -H 'Content-Type: application/json' "$@"; }

echo "== Stopping GBOC (if a previous run left it on) so only the Ops Agent runs"
sudo systemctl stop otelcol-google 2>/dev/null || true

if ! dpkg -s elasticsearch >/dev/null 2>&1; then
  echo "== Installing Elasticsearch 9.x"
  sudo DEBIAN_FRONTEND=noninteractive apt-get update -qq
  sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -qq apt-transport-https gnupg curl acl >/dev/null
  curl -fsSL https://artifacts.elastic.co/GPG-KEY-elasticsearch | sudo gpg --dearmor --yes -o /usr/share/keyrings/elasticsearch-keyring.gpg
  echo "deb [signed-by=/usr/share/keyrings/elasticsearch-keyring.gpg] https://artifacts.elastic.co/packages/9.x/apt stable main" \
    | sudo tee /etc/apt/sources.list.d/elastic-9.x.list >/dev/null
  sudo apt-get update -qq
  sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -qq elasticsearch >/dev/null
  printf -- '-Xms2g\n-Xmx2g\n' | sudo tee /etc/elasticsearch/jvm.options.d/heap.options >/dev/null   # leave room for the agents
  echo "$PW" | sudo /usr/share/elasticsearch/bin/elasticsearch-keystore add --stdin --force bootstrap.password
  sudo systemctl daemon-reload
  sudo systemctl enable elasticsearch >/dev/null 2>&1
fi
sudo systemctl start elasticsearch
for i in $(seq 1 60); do E "$U/_cluster/health" >/dev/null 2>&1 && break; sleep 2; done
if ! E -f "$U/" >/dev/null 2>&1; then
  echo "== bootstrap.password not used: setting the elastic password through the API"
  NEWPW=$(sudo /usr/share/elasticsearch/bin/elasticsearch-reset-password -u elastic -a -b -s)
  curl -sk -u "elastic:${NEWPW}" -H 'Content-Type: application/json' -X POST "$U/_security/user/elastic/_password" -d "{\"password\":\"${PW}\"}" >/dev/null
fi
E -f "$U/" >/dev/null || { echo "!! cannot log in to Elasticsearch as elastic"; exit 1; }
echo "== Elasticsearch $(E "$U/" | sed -n 's/.*"number" *: *"\([^"]*\)".*/\1/p') on $(. /etc/os-release; echo "$PRETTY_NAME"), kernel $(uname -r)"

# demo index: no replica (single node -> green) and slow logs for every request:
# search query phase at WARN, fetch phase at TRACE, indexing at DEBUG (-> several severities)
E -X DELETE "$U/demo" >/dev/null
E -X PUT "$U/demo" -d '{"settings":{"number_of_replicas":0,
  "index.search.slowlog.threshold.query.warn":"0ms",
  "index.search.slowlog.threshold.fetch.trace":"0ms",
  "index.indexing.slowlog.threshold.index.debug":"0ms"}}' >/dev/null
echo "== Elasticsearch log files:"
sudo ls -la /var/log/elasticsearch/ | grep -vE '\.gz$'

if ! dpkg -s google-cloud-ops-agent >/dev/null 2>&1; then
  echo "== Installing the Ops Agent"
  curl -sSO https://dl.google.com/cloudagents/add-google-cloud-ops-agent-repo.sh
  sudo bash add-google-cloud-ops-agent-repo.sh --also-install >/dev/null
fi
# Ops Agent Elasticsearch receivers (as in its elasticsearch9 integration test)
sudo tee /etc/google-cloud-ops-agent/config.yaml >/dev/null <<EOF
logging:
  receivers:
    elasticsearch_json:
      type: elasticsearch_json
    elasticsearch_gc:
      type: elasticsearch_gc
  service:
    pipelines:
      elasticsearch:
        receivers: [elasticsearch_json, elasticsearch_gc]
metrics:
  receivers:
    elasticsearch:
      type: elasticsearch
      endpoint: https://localhost:9200
      username: elastic
      password: ${PW}
      insecure: false
      insecure_skip_verify: true
  service:
    pipelines:
      elasticsearch:
        receivers: [elasticsearch]
EOF
sudo systemctl enable google-cloud-ops-agent >/dev/null 2>&1
echo "PHASE1_START=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
sudo systemctl restart google-cloud-ops-agent
sleep 20
echo "== Ops Agent $(dpkg -s google-cloud-ops-agent | awk '/^Version/{print $2}'):"
systemctl is-active google-cloud-ops-agent-opentelemetry-collector google-cloud-ops-agent-fluent-bit || true
