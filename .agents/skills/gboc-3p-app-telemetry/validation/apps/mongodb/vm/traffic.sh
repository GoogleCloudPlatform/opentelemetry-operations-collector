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

# Same MongoDB traffic for both runs. Usage: traffic.sh <tag> <password>   (tag = opsagent | gboc)
# Gives the different kinds of MongoDB log lines: connections, a slow query, a failed login, a restart
# (startup lines, warnings and WiredTiger messages).
set -u
TAG=${1:?usage: traffic.sh <tag> <password>}; PW=${2:?password}
m() { mongosh --quiet "$@" >/dev/null 2>&1; }
for i in 1 2 3 4 5; do
  m demo --eval "db.items.insertOne({run:'${TAG}', i:${i}}); db.items.find({name:'banana'}).toArray()"
done
# Slow query: a JS filter that busy-waits ~60 ms per document (> 100 ms total -> "Slow query" line)
m demo --eval "db.items.find({\$where: 'function(){var s=Date.now(); while(Date.now()-s<60){} return true}'}).comment('${TAG} slow').toArray()"
# Failed login ("Authentication failed")
mongosh --quiet -u otel -p wrong-password --authenticationDatabase admin --eval 'db.runCommand({ping:1})' >/dev/null 2>&1 || true
# Metrics user works
MONGO_PW="$PW" mongosh --quiet -u otel -p "$PW" --authenticationDatabase admin --eval 'db.serverStatus().ok' >/dev/null 2>&1 || echo "!! otel user login failed"
# Restart
sudo systemctl restart mongod
for i in $(seq 1 30); do mongosh --quiet --eval 'db.runCommand({ping:1}).ok' >/dev/null 2>&1 && break; sleep 1; done
echo "== traffic '${TAG}' sent at $(date -u +%H:%M:%S)Z"
sudo tail -n 2 /var/log/mongodb/mongod.log | cut -c1-220
