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

# Phase 1 (baseline) on the test VM: Apache (Debian / Ubuntu package) + the Ops Agent with its
# Apache receivers (Apache section of the public Ops Agent docs). The Debian / Ubuntu package has
# mod_status on and answers on http://127.0.0.1/server-status?auto.
# Usage: 1_baseline_ops_agent.sh
set -euo pipefail

echo "== Stopping GBOC (if a previous run left it on) so only the Ops Agent runs"
sudo systemctl stop otelcol-google 2>/dev/null || true

if ! dpkg -s apache2 >/dev/null 2>&1; then
  echo "== Installing Apache"
  sudo DEBIAN_FRONTEND=noninteractive apt-get update -qq
  sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -qq apache2 curl >/dev/null
fi
sudo systemctl enable --now apache2 >/dev/null 2>&1
echo "== $(/usr/sbin/apache2 -v 2>/dev/null | head -n 1) on $(. /etc/os-release; echo "$PRETTY_NAME")"
echo "== Apache mod_status check:"
curl -s "http://127.0.0.1/server-status?auto" | head -n 3 || true

if ! dpkg -s google-cloud-ops-agent >/dev/null 2>&1; then
  echo "== Installing the Ops Agent"
  curl -sSO https://dl.google.com/cloudagents/add-google-cloud-ops-agent-repo.sh
  sudo bash add-google-cloud-ops-agent-repo.sh --also-install >/dev/null
fi
# Apache section from the public Ops Agent docs.
sudo tee /etc/google-cloud-ops-agent/config.yaml >/dev/null <<'EOF'
logging:
  receivers:
    apache_access:
      type: apache_access
    apache_error:
      type: apache_error
  service:
    pipelines:
      apache:
        receivers: [apache_access, apache_error]
metrics:
  receivers:
    apache:
      type: apache
  service:
    pipelines:
      apache:
        receivers: [apache]
EOF
sudo systemctl enable google-cloud-ops-agent >/dev/null 2>&1
echo "PHASE1_START=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
sudo systemctl restart google-cloud-ops-agent
sleep 20
echo "== Ops Agent $(dpkg -s google-cloud-ops-agent | awk '/^Version/{print $2}'):"
systemctl is-active google-cloud-ops-agent-opentelemetry-collector google-cloud-ops-agent-fluent-bit || true
