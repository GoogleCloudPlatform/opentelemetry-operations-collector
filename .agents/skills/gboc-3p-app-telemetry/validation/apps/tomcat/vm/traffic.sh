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

# Same Tomcat traffic for both runs. Usage: traffic.sh <tag>   (tag = opsagent | gboc)
# Gives different kinds of Tomcat log lines and metric changes: pages found and not found, a POST
# with a body (bytes received), a HEAD request (Tomcat logs "-" as its size), a malformed request
# (an INFO entry with a stack trace in the Catalina log: a multi-line entry) and a restart
# (shutdown and startup lines).
set -u
TAG=${1:?usage: traffic.sh <tag>}
U=http://127.0.0.1:8080
echo -n "== traffic '${TAG}': "
for p in / /forbidden.html "/index.html?run=${TAG}" /docs/ /manager/html "/no/such/page-${TAG}"; do
  curl -s -o /dev/null -w '%{http_code} ' "$U$p"
done
curl -s -o /dev/null -w '%{http_code} ' -X POST --data "run=${TAG}&payload=$(printf 'x%.0s' $(seq 1 200))" "$U/"
curl -s -o /dev/null -w '%{http_code} ' -I "$U/"
echo
# Malformed request line -> "Error parsing HTTP request header" + stack trace (logged once per Tomcat start)
( exec 3<>/dev/tcp/127.0.0.1/8080 && printf 'G\001T / HTTP/1.1\r\nHost: localhost\r\n\r\n' >&3 && sleep 1 ) 2>/dev/null
sleep 2
# Restart: shutdown and startup lines
sudo systemctl restart tomcat10
for i in $(seq 1 60); do curl -s -o /dev/null "$U/" && break; sleep 2; done
curl -s -o /dev/null -w "== after restart: %{http_code}\n" "$U/forbidden.html"
echo "== traffic '${TAG}' sent at $(date -u +%H:%M:%S)Z"
sudo ls -la /var/log/tomcat10/ | tail -n 4
