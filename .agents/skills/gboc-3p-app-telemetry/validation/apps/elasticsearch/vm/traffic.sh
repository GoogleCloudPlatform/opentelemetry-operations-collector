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

# Same Elasticsearch traffic for both runs. Usage: traffic.sh <tag> <password>   (tag = opsagent | gboc)
# Gives the different kinds of Elasticsearch log lines: indexing and search slow logs (DEBUG, WARN,
# TRACE), a deprecation warning, a failed login, a bad query, and a restart (startup and shutdown
# lines in the server log, new GC log lines).
set -u
TAG=${1:?usage: traffic.sh <tag> <password>}; PW=${2:?password}
U=https://localhost:9200
E() { curl -sk -u "elastic:${PW}" -H 'Content-Type: application/json' -o /dev/null -w '%{http_code} ' "$@"; }
echo -n "== traffic '${TAG}': "
for i in 1 2 3 4 5; do
  E -X POST "$U/demo/_doc?refresh=true" -d "{\"run\":\"${TAG}\",\"i\":${i},\"name\":\"item-${i}\"}"
done
for i in 1 2 3; do E "$U/demo/_search?q=run:${TAG}"; done
E -X PUT "$U/.demo-${TAG}-$(date +%s)"                         # index name with a dot -> deprecation log
E -X POST "$U/demo/_search" -d '{"query":{"no_such_query":{}}}'   # bad query (400)
curl -sk -u "elastic:wrong-password" -o /dev/null -w '%{http_code} ' "$U/"   # failed login (401)
echo
# Restart: shutdown and startup lines, warnings, new GC log lines
sudo systemctl restart elasticsearch
for i in $(seq 1 60); do curl -sk -f -u "elastic:${PW}" "$U/_cluster/health" >/dev/null 2>&1 && break; sleep 2; done
E "$U/demo/_search?q=name:item-1" >/dev/null
echo "== traffic '${TAG}' sent at $(date -u +%H:%M:%S)Z"
sudo tail -n 2 /var/log/elasticsearch/elasticsearch_server.json | cut -c1-220
