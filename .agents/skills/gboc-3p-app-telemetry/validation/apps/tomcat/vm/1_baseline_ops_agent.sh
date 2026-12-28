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

# Phase 1 (baseline) on the test VM: Tomcat 10 (Debian 12 package, OpenJDK 17) + the Ops Agent with
# its Tomcat receivers. Same setup as the Ops Agent's tomcat integration test: JMX on port 8050
# without authentication or SSL, default receiver endpoint (localhost:8050).
# Usage: 1_baseline_ops_agent.sh
set -euo pipefail
U=http://127.0.0.1:8080

echo "== Stopping GBOC and the JMX Scraper (if a previous run left them on) so only the Ops Agent runs"
sudo systemctl stop otelcol-google otel-jmx-scraper-tomcat otel-jmx-scraper 2>/dev/null || true

if ! dpkg -s tomcat10 >/dev/null 2>&1; then
  echo "== Installing OpenJDK 17 and Tomcat 10 (Debian 12 packages)"
  sudo DEBIAN_FRONTEND=noninteractive apt-get update -qq
  sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -qq openjdk-17-jdk-headless tomcat10 curl acl >/dev/null
fi
# JMX on port 8050, as in the Ops Agent's integration test
sudo mkdir -p /etc/systemd/system/tomcat10.service.d
sudo tee /etc/systemd/system/tomcat10.service.d/local.conf >/dev/null <<'EOF'
[Service]
Environment="CATALINA_OPTS=-Dcom.sun.management.jmxremote.port=8050 -Dcom.sun.management.jmxremote.host=127.0.0.1 -Djava.rmi.server.hostname=127.0.0.1 -Dcom.sun.management.jmxremote.authenticate=false -Dcom.sun.management.jmxremote.ssl=false"
Environment="JAVA_OPTS=-Djava.awt.headless=true"
EOF
sudo systemctl daemon-reload
sudo systemctl enable tomcat10 >/dev/null 2>&1
sudo systemctl restart tomcat10
for i in $(seq 1 60); do curl -s -o /dev/null "$U/" && break; sleep 2; done
echo "== Tomcat $(dpkg -s tomcat10 | awk '/^Version/{print $2}') on $(. /etc/os-release; echo "$PRETTY_NAME"), $(java -version 2>&1 | head -1)"
echo "== listening on 8050 (JMX): $(sudo ss -ltn | grep -c ':8050 ')"
echo "== Tomcat log files:"
sudo ls -la /var/log/tomcat10/

if ! dpkg -s google-cloud-ops-agent >/dev/null 2>&1; then
  echo "== Installing the Ops Agent"
  curl -sSO https://dl.google.com/cloudagents/add-google-cloud-ops-agent-repo.sh
  sudo bash add-google-cloud-ops-agent-repo.sh --also-install >/dev/null
fi
# Ops Agent Tomcat receivers (as in its tomcat integration test)
sudo tee /etc/google-cloud-ops-agent/config.yaml >/dev/null <<'EOF'
logging:
  receivers:
    tomcat_system:
      type: tomcat_system
    tomcat_access:
      type: tomcat_access
  service:
    pipelines:
      tomcat:
        receivers: [tomcat_system, tomcat_access]
metrics:
  receivers:
    tomcat:
      type: tomcat
  service:
    pipelines:
      tomcat:
        receivers: [tomcat]
EOF
sudo systemctl enable google-cloud-ops-agent >/dev/null 2>&1
echo "PHASE1_START=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
sudo systemctl restart google-cloud-ops-agent
sleep 20
echo "== Ops Agent $(dpkg -s google-cloud-ops-agent | awk '/^Version/{print $2}'):"
systemctl is-active google-cloud-ops-agent-opentelemetry-collector google-cloud-ops-agent-fluent-bit || true
