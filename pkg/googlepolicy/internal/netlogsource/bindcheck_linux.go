// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

//go:build linux

package netlogsource

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

const unprivilegedPortStartPath = "/proc/sys/net/ipv4/ip_unprivileged_port_start"

// Overridable hooks for deterministic unit testing of Linux capability checks.
var (
	readUnprivilegedPortStartFunc = readUnprivilegedPortStart
	hasCapNetBindServiceFunc      = hasCapNetBindService
)

func defaultCheckBindPermission(port uint16) error {
	start, ok := readUnprivilegedPortStartFunc()
	if !ok {
		// Fail open if /proc cannot be read or parsed so restricted environments
		// do not spuriously reject valid policies.
		return nil
	}
	if int(port) >= start {
		return nil
	}
	hasCap, ok := hasCapNetBindServiceFunc()
	if !ok || hasCap {
		return nil
	}
	return fmt.Errorf(
		"%w: port %d is below net.ipv4.ip_unprivileged_port_start (%d) and process lacks CAP_NET_BIND_SERVICE",
		ErrPrivilegedPortPermissionDenied,
		port,
		start,
	)
}

func readUnprivilegedPortStart() (int, bool) {
	data, err := os.ReadFile(unprivilegedPortStartPath)
	if err != nil {
		return 0, false
	}
	val, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || val < 0 {
		return 0, false
	}
	return val, true
}

func hasCapNetBindService() (bool, bool) {
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capget(&hdr, &data[0]); err != nil {
		// Fail open if capget is unavailable (for example under strict seccomp).
		return false, false
	}
	// CAP_NET_BIND_SERVICE is capability 10 (< 32), stored in data[0].Effective.
	const capBit = uint32(1 << unix.CAP_NET_BIND_SERVICE)
	return data[0].Effective&capBit != 0, true
}
