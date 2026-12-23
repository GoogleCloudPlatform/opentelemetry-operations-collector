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

REF_RE='^[^/[:space:]]+/[^:@[:space:]]+:([^:@[:space:]]+)@sha256:[0-9a-f]{64}$'
if [[ -z "$GO_VERSION" || ! "$BUILD_CONTAINER" =~ $REF_RE ]]; then
  echo "ERROR: expected go_version in $SPEC_FILE ('$GO_VERSION') and BUILD_CONTAINER in $GCL_FILE in '<image>:<tag>@sha256:<digest>' format (got '$BUILD_CONTAINER')." >&2
  exit 1
fi

IMAGE_TAG="${BASH_REMATCH[1]}"
if [[ "$IMAGE_TAG" == "$GO_VERSION" || "$IMAGE_TAG" == "${GO_VERSION}-"* ]]; then
  echo "OK: BUILD_CONTAINER tag ($IMAGE_TAG) matches go_version ($GO_VERSION)"
  exit 0
fi

echo "ERROR: BUILD_CONTAINER tag in $GCL_FILE does not match go_version in $SPEC_FILE." >&2
echo "  Spec go_version:     $GO_VERSION" >&2
echo "  BUILD_CONTAINER tag: $IMAGE_TAG" >&2
echo "  Update BUILD_CONTAINER in $GCL_FILE to :${GO_VERSION}@sha256:<digest>." >&2
exit 1
