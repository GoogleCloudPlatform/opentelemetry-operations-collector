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

// Package netlogsource provides shared listen-address validation, canonicalization,
// wildcard subsumption, deterministic receiver ID derivation, and privileged-port
// capability pre-checks for network log source policies (UDP and TCP).
package netlogsource

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

var (
	// ErrMissingListenAddress is returned when listen_address is empty.
	ErrMissingListenAddress = errors.New("listen_address cannot be empty")
	// ErrInvalidListenAddress is returned when listen_address is not a valid explicit IPv4:port or [IPv6]:port literal.
	ErrInvalidListenAddress = errors.New("invalid listen_address")
	// ErrPrivilegedPortPermissionDenied is returned when binding a privileged port without required OS capability.
	ErrPrivilegedPortPermissionDenied = errors.New("insufficient privileges to bind privileged port")
)

// dualStackHost reports whether an unspecified IPv6 listener ([::]:P) opens a
// dual-stack socket covering IPv4 traffic on the same port on this OS.
// Overridable in tests.
var dualStackHost = runtime.GOOS != "openbsd" && runtime.GOOS != "dragonfly"

// CheckBindPermissionFunc checks whether the current process can bind the given
// port. Overridable in tests.
var CheckBindPermissionFunc = defaultCheckBindPermission

// CheckBindPermission validates that the current process holds any OS privilege
// required to bind port (for example CAP_NET_BIND_SERVICE on Linux for ports
// below net.ipv4.ip_unprivileged_port_start).
func CheckBindPermission(port uint16) error {
	return CheckBindPermissionFunc(port)
}

// ParseListenAddress validates and canonicalizes an explicit IPv4:port or
// [IPv6]:port socket address literal.
//
// It rejects empty values, NUL bytes, '$' characters, Unicode whitespace, bare
// ports, DNS hostnames, unbracketed IPv6 literals, IPv6 zone IDs, port 0,
// out-of-range ports, and leading zeros in IPv4 octets or port numbers.
// Canonicalization normalizes IPv6 formatting and unmaps IPv4-mapped IPv6
// addresses (such as [::ffff:127.0.0.1]:1514 -> 127.0.0.1:1514).
func ParseListenAddress(raw string) (netip.AddrPort, error) {
	if raw == "" {
		return netip.AddrPort{}, ErrMissingListenAddress
	}
	if strings.ContainsRune(raw, '\x00') {
		return netip.AddrPort{}, fmt.Errorf("%w: must not contain NUL characters", ErrInvalidListenAddress)
	}
	if strings.ContainsRune(raw, '$') {
		return netip.AddrPort{}, fmt.Errorf("%w: must not contain '$' characters", ErrInvalidListenAddress)
	}
	if strings.IndexFunc(raw, unicode.IsSpace) != -1 {
		return netip.AddrPort{}, fmt.Errorf("%w: must not contain whitespace", ErrInvalidListenAddress)
	}

	var hostStr, portStr string
	wantIPv6 := false

	if strings.HasPrefix(raw, "[") {
		closeIdx := strings.Index(raw, "]:")
		if closeIdx <= 1 {
			return netip.AddrPort{}, fmt.Errorf("%w: must be formatted as [IPv6]:port", ErrInvalidListenAddress)
		}
		hostStr = raw[1:closeIdx]
		portStr = raw[closeIdx+2:]
		wantIPv6 = true
		if strings.ContainsAny(hostStr, "[]%") {
			return netip.AddrPort{}, fmt.Errorf("%w: must specify a valid bracketed IPv6 literal without a zone identifier", ErrInvalidListenAddress)
		}
	} else {
		colonIdx := strings.IndexByte(raw, ':')
		if colonIdx <= 0 || strings.LastIndexByte(raw, ':') != colonIdx {
			return netip.AddrPort{}, fmt.Errorf("%w: must be formatted as IPv4:port or [IPv6]:port", ErrInvalidListenAddress)
		}
		hostStr = raw[:colonIdx]
		portStr = raw[colonIdx+1:]
	}

	addr, err := netip.ParseAddr(hostStr)
	if err != nil || addr.Zone() != "" || (wantIPv6 && !addr.Is6()) || (!wantIPv6 && !addr.Is4()) {
		if wantIPv6 {
			return netip.AddrPort{}, fmt.Errorf("%w: must specify a valid bracketed IPv6 literal without a zone identifier", ErrInvalidListenAddress)
		}
		return netip.AddrPort{}, fmt.Errorf("%w: must specify a valid dotted-decimal IPv4 literal without leading zeros", ErrInvalidListenAddress)
	}

	port, err := parsePort(portStr)
	if err != nil {
		return netip.AddrPort{}, err
	}

	return netip.AddrPortFrom(addr.Unmap(), port), nil
}

func parsePort(portStr string) (uint16, error) {
	if len(portStr) == 0 || len(portStr) > 5 {
		return 0, fmt.Errorf("%w: port must be between 1 and 65535 without leading zeros", ErrInvalidListenAddress)
	}
	if portStr[0] < '1' || portStr[0] > '9' {
		return 0, fmt.Errorf("%w: port must be between 1 and 65535 without leading zeros", ErrInvalidListenAddress)
	}
	for i := 1; i < len(portStr); i++ {
		if portStr[i] < '0' || portStr[i] > '9' {
			return 0, fmt.Errorf("%w: port must be between 1 and 65535 without leading zeros", ErrInvalidListenAddress)
		}
	}
	p, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil || p == 0 {
		return 0, fmt.Errorf("%w: port must be between 1 and 65535 without leading zeros", ErrInvalidListenAddress)
	}
	return uint16(p), nil
}

// ConsolidateAddresses deduplicates canonical listen addresses and applies
// order-independent wildcard subsumption on each port:
//   - 0.0.0.0:P subsumes specific IPv4 addresses on port P.
//   - [::]:P subsumes specific IPv6 addresses on port P and, on dual-stack hosts,
//     all IPv4 addresses (including 0.0.0.0:P) on port P.
//   - On dual-stack hosts, combining 0.0.0.0:P with any specific IPv6 address on
//     port P also merges into [::]:P because Go's net.ListenUDP("udp", 0.0.0.0:P)
//     binds a dual-stack AF_INET6 (IPV6_V6ONLY=0) socket on [::]:P and would
//     otherwise fail with EADDRINUSE against a concurrent IPv6 listener on port P.
//
// The returned slice is deterministically sorted by ReceiverName.
func ConsolidateAddresses(addrs []netip.AddrPort) []netip.AddrPort {
	if len(addrs) == 0 {
		return nil
	}

	type portBucket struct {
		hasV4Wildcard bool
		hasV6Wildcard bool
		v4Specific    map[netip.AddrPort]struct{}
		v6Specific    map[netip.AddrPort]struct{}
	}

	buckets := make(map[uint16]*portBucket)
	for _, raw := range addrs {
		if !raw.IsValid() || raw.Port() == 0 {
			continue
		}
		ap := netip.AddrPortFrom(raw.Addr().Unmap(), raw.Port())
		b := buckets[ap.Port()]
		if b == nil {
			b = &portBucket{
				v4Specific: make(map[netip.AddrPort]struct{}),
				v6Specific: make(map[netip.AddrPort]struct{}),
			}
			buckets[ap.Port()] = b
		}
		addr := ap.Addr()
		switch {
		case addr.Is4() && addr.IsUnspecified():
			b.hasV4Wildcard = true
		case addr.Is6() && addr.IsUnspecified():
			b.hasV6Wildcard = true
		case addr.Is4():
			b.v4Specific[ap] = struct{}{}
		case addr.Is6():
			b.v6Specific[ap] = struct{}{}
		}
	}

	result := make([]netip.AddrPort, 0, len(addrs))
	for port, b := range buckets {
		if b.hasV6Wildcard || (dualStackHost && b.hasV4Wildcard && len(b.v6Specific) > 0) {
			result = append(result, netip.AddrPortFrom(netip.IPv6Unspecified(), port))
			if dualStackHost {
				// Dual-stack [::]:P covers both IPv6 and IPv4 on port.
				continue
			}
		} else {
			for ap := range b.v6Specific {
				result = append(result, ap)
			}
		}

		if b.hasV4Wildcard {
			result = append(result, netip.AddrPortFrom(netip.AddrFrom4([4]byte{}), port))
		} else {
			for ap := range b.v4Specific {
				result = append(result, ap)
			}
		}
	}

	slices.SortFunc(result, func(a, b netip.AddrPort) int {
		return strings.Compare(ReceiverName(a), ReceiverName(b))
	})
	return result
}

// ReceiverName returns a deterministic, collision-free, namespaced OpenTelemetry
// component ID suffix for a canonical listen address.
//
// IPv4 addresses map bijectively to "googlecontrolplane_v4_<a_b_c_d>_<port>" and
// IPv6 addresses map bijectively to "googlecontrolplane_v6_<8_hex_groups>_<port>".
// Only lowercase ASCII letters, digits, and underscores are used so the ID is
// safe across YAML, confmap "::" delimiters, and OpenTelemetry component IDs.
func ReceiverName(ap netip.AddrPort) string {
	if !ap.IsValid() {
		return ""
	}
	addr := ap.Addr().Unmap()
	if addr.Is4() {
		b := addr.As4()
		return fmt.Sprintf("googlecontrolplane_v4_%d_%d_%d_%d_%d", b[0], b[1], b[2], b[3], ap.Port())
	}
	b := addr.As16()
	return fmt.Sprintf(
		"googlecontrolplane_v6_%x_%x_%x_%x_%x_%x_%x_%x_%d",
		binary.BigEndian.Uint16(b[0:2]),
		binary.BigEndian.Uint16(b[2:4]),
		binary.BigEndian.Uint16(b[4:6]),
		binary.BigEndian.Uint16(b[6:8]),
		binary.BigEndian.Uint16(b[8:10]),
		binary.BigEndian.Uint16(b[10:12]),
		binary.BigEndian.Uint16(b[12:14]),
		binary.BigEndian.Uint16(b[14:16]),
		ap.Port(),
	)
}
