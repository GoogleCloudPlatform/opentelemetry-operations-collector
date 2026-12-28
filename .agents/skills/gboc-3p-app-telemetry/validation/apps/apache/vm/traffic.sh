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

# Sends the same Apache traffic in both runs. Usage: ./traffic.sh <tag>   (tag = opsagent | gboc)
# The tag goes into the request URLs so the two runs can be told apart in Cloud Logging.
set -u
TAG=${1:?usage: traffic.sh <tag>}
for i in $(seq 1 10); do
  curl -s -o /dev/null "http://127.0.0.1/?run=${TAG}&i=${i}"                                        # 200
  curl -s -o /dev/null "http://127.0.0.1/nopage-${TAG}-${i}"                                        # 404
  curl -s -o /dev/null -A "Mozilla/5.0 (gboc-test ${TAG})" -e "http://example.com/${TAG}" "http://127.0.0.1/?ref=${TAG}"  # referer + UA
done
curl -s -o /dev/null -H "If-Modified-Since: $(date -u -R)" "http://127.0.0.1/?cached=${TAG}"         # 304, size "-"
curl -s -o /dev/null "http://127.0.0.1/.htaccess?denied=${TAG}"                                     # 403 + error.log line with [client]
sudo apachectl graceful                                                                              # notice lines in error.log
sleep 2
echo "== traffic '${TAG}' sent at $(date -u +%H:%M:%S)Z"
sudo tail -n 2 /var/log/apache2/access.log
sudo tail -n 3 /var/log/apache2/error.log
