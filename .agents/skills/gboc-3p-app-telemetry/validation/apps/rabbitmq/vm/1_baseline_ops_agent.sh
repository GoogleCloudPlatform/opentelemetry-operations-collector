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

# Phase 1 (baseline) on the test VM: RabbitMQ (Debian 12 package) + the Ops Agent with its RabbitMQ
# receivers. Same setup as the Ops Agent's rabbitmq integration test: management plugin, vhost "dev"
# with exchange "webex" bound to queue "webq1", and a user with the "monitoring" tag for the metrics.
# Usage: 1_baseline_ops_agent.sh <password-for-the-rabbitmq-users>
set -euo pipefail
PW="${1:?usage: 1_baseline_ops_agent.sh <password>}"
U=http://127.0.0.1:15672
A() { curl -s -u "admin:${PW}" -H 'content-type:application/json' "$@"; }

echo "== Stopping GBOC (if a previous run left it on) so only the Ops Agent runs"
sudo systemctl stop otelcol-google 2>/dev/null || true

if ! dpkg -s rabbitmq-server >/dev/null 2>&1; then
  echo "== Installing RabbitMQ (Debian 12 package)"
  sudo DEBIAN_FRONTEND=noninteractive apt-get update -qq
  sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -qq rabbitmq-server curl acl >/dev/null
fi
sudo systemctl enable --now rabbitmq-server >/dev/null 2>&1
sudo rabbitmq-plugins enable rabbitmq_management >/dev/null
for i in $(seq 1 30); do curl -s -o /dev/null "$U/" && break; sleep 2; done
sudo rabbitmqctl list_vhosts -q | grep -qx dev || sudo rabbitmqctl add_vhost dev >/dev/null
for user in admin otel; do
  sudo rabbitmqctl list_users -q | grep -q "^${user}\b" || sudo rabbitmqctl add_user "$user" "$PW" >/dev/null
  sudo rabbitmqctl change_password "$user" "$PW" >/dev/null
done
sudo rabbitmqctl set_user_tags admin administrator >/dev/null
sudo rabbitmqctl set_permissions -p dev admin ".*" ".*" ".*" >/dev/null
sudo rabbitmqctl set_user_tags otel monitoring >/dev/null          # metrics user, as in the Ops Agent docs
sudo rabbitmqctl set_permissions -p dev otel "" "" ".*" >/dev/null
A -X PUT "$U/api/exchanges/dev/webex" -d '{"type":"direct","auto_delete":false,"durable":true,"internal":false,"arguments":{}}' >/dev/null
A -X PUT "$U/api/queues/dev/webq1" -d '{"auto_delete":false,"durable":true,"arguments":{}}' >/dev/null
A -X POST "$U/api/bindings/dev/e/webex/q/webq1" -d '{"routing_key":"webq1","arguments":{}}' >/dev/null
echo "== RabbitMQ $(sudo rabbitmqctl version 2>/dev/null) on $(. /etc/os-release; echo "$PRETTY_NAME"), kernel $(uname -r)"
echo "== RabbitMQ log files:"
sudo ls -la /var/log/rabbitmq/

if ! dpkg -s google-cloud-ops-agent >/dev/null 2>&1; then
  echo "== Installing the Ops Agent"
  curl -sSO https://dl.google.com/cloudagents/add-google-cloud-ops-agent-repo.sh
  sudo bash add-google-cloud-ops-agent-repo.sh --also-install >/dev/null
fi
# Ops Agent RabbitMQ receivers (as in its rabbitmq integration test)
sudo tee /etc/google-cloud-ops-agent/config.yaml >/dev/null <<EOF
logging:
  receivers:
    rabbitmq:
      type: rabbitmq
  service:
    pipelines:
      rabbitmq:
        receivers: [rabbitmq]
metrics:
  receivers:
    rabbitmq:
      type: rabbitmq
      username: otel
      password: ${PW}
  service:
    pipelines:
      rabbitmq:
        receivers: [rabbitmq]
EOF
sudo systemctl enable google-cloud-ops-agent >/dev/null 2>&1
echo "PHASE1_START=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
sudo systemctl restart google-cloud-ops-agent
sleep 20
echo "== Ops Agent $(dpkg -s google-cloud-ops-agent | awk '/^Version/{print $2}'):"
systemctl is-active google-cloud-ops-agent-opentelemetry-collector google-cloud-ops-agent-fluent-bit || true
