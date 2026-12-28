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

# Same RabbitMQ traffic for both runs. Usage: traffic.sh <tag> <password>   (tag = opsagent | gboc)
# Gives different kinds of RabbitMQ log lines and metric changes: messages published and consumed
# through the management API, a failed HTTP login, a broken AMQP handshake, a user created and
# deleted, and a restart (shutdown and startup lines).
set -u
TAG=${1:?usage: traffic.sh <tag> <password>}; PW=${2:?password}
U=http://127.0.0.1:15672
A() { curl -s -u "admin:${PW}" -H 'content-type:application/json' -o /dev/null -w '%{http_code} ' "$@"; }
echo -n "== traffic '${TAG}': "
for i in 1 2 3 4 5; do
  A -X POST "$U/api/exchanges/dev/webex/publish" \
    -d "{\"properties\":{},\"routing_key\":\"webq1\",\"payload\":\"${TAG}-${i}\",\"payload_encoding\":\"string\"}"
done
A -X POST "$U/api/queues/dev/webq1/get" -d '{"count":3,"ackmode":"ack_requeue_false","encoding":"auto"}'
curl -s -u "otel:wrong-password" -o /dev/null -w '%{http_code} ' "$U/api/overview"   # failed login (401)
echo
( exec 3<>/dev/tcp/127.0.0.1/5672 && printf 'NOT-AMQP\r\n\r\n' >&3 && sleep 1 ) 2>/dev/null   # broken AMQP handshake
sudo rabbitmqctl add_user "tmp-${TAG}" "x${RANDOM}" >/dev/null 2>&1
sudo rabbitmqctl delete_user "tmp-${TAG}" >/dev/null 2>&1
# Restart: shutdown and startup lines
sudo systemctl restart rabbitmq-server
for i in $(seq 1 30); do curl -s -f -o /dev/null -u "admin:${PW}" "$U/api/overview" && break; sleep 2; done
echo "== traffic '${TAG}' sent at $(date -u +%H:%M:%S)Z"
sudo tail -n 2 "/var/log/rabbitmq/rabbit@$(hostname -s).log" | cut -c1-220
