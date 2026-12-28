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

# Installs GBOC on the test VM the way the otelcol-google package does (binary, user, systemd unit,
# /etc/otelcol-google), unless it is already installed. Expects otelcol-google,
# otelcol-google.service and otelcol-google.conf in the home directory in that case.
# validate.sh runs this before an app's 2_start_gboc.sh.
set -euo pipefail
if [ ! -x /usr/bin/otelcol-google ]; then
  echo "== Installing GBOC like the package does"
  sudo install -m 0755 ~/otelcol-google /usr/bin/otelcol-google
  getent passwd otelcol-google >/dev/null || sudo useradd --system --user-group --no-create-home --shell /sbin/nologin otelcol-google
  sudo install -d -o otelcol-google -g otelcol-google /var/lib/otelcol-google   # file_storage
  sudo install -d /etc/otelcol-google
  sudo install -m 0644 ~/otelcol-google.service /etc/systemd/system/otelcol-google.service
  sudo install -m 0640 -g otelcol-google ~/otelcol-google.conf /etc/otelcol-google/otelcol-google.conf
  sudo systemctl daemon-reload
fi
