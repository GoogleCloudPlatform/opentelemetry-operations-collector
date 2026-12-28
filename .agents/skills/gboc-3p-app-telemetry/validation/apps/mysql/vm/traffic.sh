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

# Same MySQL traffic for both runs. Usage: traffic.sh <tag> <password>   (tag = opsagent | gboc)
set -u
TAG=${1:?usage: traffic.sh <tag> <password>}; PW=${2:?password}
q() { MYSQL_PWD="$PW" mysql -uotel "$@" >/dev/null; }
for i in 1 2 3 4 5; do
  q -e "SELECT /* ${TAG} ${i} */ name FROM demo.items WHERE id = $(( i % 3 + 1 ));"
done
# A query written on several lines (general log multiline entry)
q demo -e "SELECT /* ${TAG} multi */ name,
       id
  FROM items
 WHERE id < 3;"
# Slow queries (slow log)
q -e "SELECT /* ${TAG} slow1 */ SLEEP(1.5);"
q demo -e "SELECT /* ${TAG} slow2 */ * FROM items WHERE SLEEP(0.6) = 0;"
# Failed login (error log "Access denied" note)
MYSQL_PWD=wrong mysql -unobody -e "SELECT 1" >/dev/null 2>&1 || true
# Restart (System/Warning lines in the error log, header lines in general/slow logs)
sudo systemctl restart mysql
sleep 3
echo "== traffic '${TAG}' sent at $(date -u +%H:%M:%S)Z"
sudo tail -n 3 /var/log/mysql/error.log
sudo tail -n 4 /var/log/mysql/slow.log
