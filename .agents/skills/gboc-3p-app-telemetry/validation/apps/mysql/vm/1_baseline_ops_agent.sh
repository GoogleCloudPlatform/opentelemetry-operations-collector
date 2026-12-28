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

# Phase 1 (baseline) on the test VM: MySQL 8 (Ubuntu mysql-server package) + the Ops Agent with its
# MySQL receivers (MySQL section of the public Ops Agent docs). Validated on Ubuntu 24.04.
# Usage: 1_baseline_ops_agent.sh <password-for-mysql-user-otel>
set -euo pipefail
PW="${1:?usage: 1_baseline_ops_agent.sh <password>}"

echo "== Stopping GBOC (if a previous run left it on) so only the Ops Agent runs"
sudo systemctl stop otelcol-google 2>/dev/null || true

if ! dpkg -s mysql-server >/dev/null 2>&1; then
  echo "== Installing MySQL"
  sudo DEBIAN_FRONTEND=noninteractive apt-get update -qq
  sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -qq mysql-server >/dev/null
fi

# Turn on the general and slow query logs, kept in /var/log/mysql (readable by group adm),
# and log notes (e.g. "Access denied") to the error log.
sudo tee /etc/mysql/mysql.conf.d/zz-gboc-test.cnf >/dev/null <<'EOF'
[mysqld]
general_log = 1
general_log_file = /var/log/mysql/general.log
slow_query_log = 1
slow_query_log_file = /var/log/mysql/slow.log
long_query_time = 1
log_slow_extra = ON
log_error_verbosity = 3
EOF
sudo systemctl restart mysql
# Monitoring user for the metrics receiver + demo data
sudo mysql -e "CREATE USER IF NOT EXISTS 'otel'@'localhost' IDENTIFIED BY '${PW}';
  ALTER USER 'otel'@'localhost' IDENTIFIED BY '${PW}';
  GRANT PROCESS, REPLICATION CLIENT, SELECT ON *.* TO 'otel'@'localhost';
  CREATE DATABASE IF NOT EXISTS demo;
  CREATE TABLE IF NOT EXISTS demo.items (id INT PRIMARY KEY, name VARCHAR(50));
  INSERT IGNORE INTO demo.items VALUES (1,'apple'),(2,'banana'),(3,'cherry');"
echo "== MySQL $(mysql --version | awk '{print $3}') on $(. /etc/os-release; echo "$PRETTY_NAME"), log files:"
sudo ls -la /var/log/mysql/

if ! dpkg -s google-cloud-ops-agent >/dev/null 2>&1; then
  echo "== Installing the Ops Agent"
  curl -sSO https://dl.google.com/cloudagents/add-google-cloud-ops-agent-repo.sh
  sudo bash add-google-cloud-ops-agent-repo.sh --also-install >/dev/null 2>&1
fi
# MySQL section from the public Ops Agent docs (general/slow paths point at /var/log/mysql).
sudo tee /etc/google-cloud-ops-agent/config.yaml >/dev/null <<EOF
logging:
  receivers:
    mysql_error:
      type: mysql_error
    mysql_general:
      type: mysql_general
      include_paths: [/var/log/mysql/general.log]
    mysql_slow:
      type: mysql_slow
      include_paths: [/var/log/mysql/slow.log]
  service:
    pipelines:
      mysql:
        receivers: [mysql_error, mysql_general, mysql_slow]
metrics:
  receivers:
    mysql:
      type: mysql
      username: otel
      password: ${PW}
  service:
    pipelines:
      mysql:
        receivers: [mysql]
EOF
sudo systemctl enable google-cloud-ops-agent >/dev/null 2>&1
echo "PHASE1_START=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
sudo systemctl restart google-cloud-ops-agent
sleep 20
echo "== Ops Agent $(dpkg -s google-cloud-ops-agent | awk '/^Version/{print $2}'):"
systemctl is-active google-cloud-ops-agent-opentelemetry-collector google-cloud-ops-agent-fluent-bit || true
