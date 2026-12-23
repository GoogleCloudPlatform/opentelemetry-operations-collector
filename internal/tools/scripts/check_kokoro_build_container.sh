#!/usr/bin/env bash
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

set -euo pipefail

SPEC_FILE="${1:-specs/google-built-opentelemetry-collector.yaml}"
GCL_FILE="${2:-kokoro/config/build/build_image.gcl}"

GO_VERSION="$(awk '/^go_version:/ { gsub(/["\047\r]/, "", $2); print $2; exit }' "$SPEC_FILE")"
BUILD_CONTAINER="$(awk '
  { sub(/\/\/.*/, "") } # Ignore commented-out pins.
  /key[ \t]*=[ \t]*["\047]BUILD_CONTAINER["\047]/ { found=1 }
  found && sub(/.*value[ \t]*=/, "") { in_val=1 }
  found && in_val && match($0, /("[^"]*"|\047[^\047]*\047)/) {
    print substr($0, RSTART + 1, RLENGTH - 2)
    exit
  }
  found && /\}/ { exit }
' "$GCL_FILE")"

if [[ -z "$GO_VERSION" || ! "$BUILD_CONTAINER" =~ ^[^/[:space:]]+/[^:@[:space:]]+(:[^@[:space:]]+)?@sha256:[0-9a-f]{64}$ ]]; then
  echo "ERROR: failed to parse go_version ('$GO_VERSION') from $SPEC_FILE or BUILD_CONTAINER ('$BUILD_CONTAINER') from $GCL_FILE" >&2
  exit 1
fi

IMAGE_REF="${BUILD_CONTAINER%@*}"
PINNED_DIGEST="${BUILD_CONTAINER#*@}"
REGISTRY="${IMAGE_REF%%/*}"
REPOSITORY="${IMAGE_REF#*/}"
REPOSITORY="${REPOSITORY%%:*}"

TAGS_URL="https://${REGISTRY}/v2/${REPOSITORY}/tags/list"
if ! TAGS_JSON="$(curl -fsS --retry 3 --retry-all-errors --max-time 30 "$TAGS_URL")"; then
  echo "ERROR: failed to query $TAGS_URL" >&2
  exit 1
fi

if ! jq -e 'type == "object" and (.manifest | type == "object")' >/dev/null 2>&1 <<<"$TAGS_JSON"; then
  echo "ERROR: unexpected response from $TAGS_URL (expected JSON with .manifest digest map)" >&2
  exit 1
fi

MATCHED_TAG="$(jq -r --arg d "$PINNED_DIGEST" --arg v "$GO_VERSION" '
  (.manifest[$d].tag // []) | map(select(. == $v or startswith($v + "-"))) | first // empty
' <<<"$TAGS_JSON")"

if [[ -n "$MATCHED_TAG" ]]; then
  echo "OK: BUILD_CONTAINER ($PINNED_DIGEST) has tag $MATCHED_TAG (matches go_version $GO_VERSION)"
  exit 0
fi

ACTUAL_TAGS="$(jq -r --arg d "$PINNED_DIGEST" '(.manifest[$d].tag // []) | join(", ")' <<<"$TAGS_JSON")"
EXPECTED="$(jq -r --arg v "$GO_VERSION" '
  .manifest | to_entries[] | select((.value.tag // []) | any(. == $v or startswith($v + "-")))
  | "  \(.key) (\(.value.tag | join(", ")))"
' <<<"$TAGS_JSON")"

echo "ERROR: BUILD_CONTAINER digest in $GCL_FILE does not match go_version in $SPEC_FILE." >&2
echo "  Spec go_version: $GO_VERSION" >&2
echo "  Pinned digest:   $PINNED_DIGEST (tags: ${ACTUAL_TAGS:-none})" >&2
echo "  Expected digest(s) for Go $GO_VERSION:" >&2
echo "${EXPECTED:-  (none found)}" >&2
exit 1
