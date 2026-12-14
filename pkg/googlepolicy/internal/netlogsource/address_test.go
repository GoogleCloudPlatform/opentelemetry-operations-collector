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

package netlogsource

import (
	"errors"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseListenAddress_Valid(t *testing.T) {
	tests := []struct {
		name      string
		raw       string
		canonical string
	}{
		{name: "ipv4 loopback", raw: "127.0.0.1:1514", canonical: "127.0.0.1:1514"},
		{name: "ipv4 wildcard", raw: "0.0.0.0:514", canonical: "0.0.0.0:514"},
		{name: "ipv4 min port", raw: "10.0.0.1:1", canonical: "10.0.0.1:1"},
		{name: "ipv4 max port", raw: "192.168.1.10:65535", canonical: "192.168.1.10:65535"},
		{name: "ipv6 loopback", raw: "[::1]:1514", canonical: "[::1]:1514"},
		{name: "ipv6 wildcard", raw: "[::]:5514", canonical: "[::]:5514"},
		{name: "ipv6 normalized", raw: "[0000:0000:0000:0000:0000:0000:0000:0001]:1514", canonical: "[::1]:1514"},
		{name: "ipv6 uppercase hex", raw: "[2001:DB8::1]:1514", canonical: "[2001:db8::1]:1514"},
		{name: "ipv4-mapped ipv6 unmaps to ipv4", raw: "[::ffff:127.0.0.1]:1514", canonical: "127.0.0.1:1514"},
		{name: "ipv4-mapped ipv6 hex unmaps to ipv4", raw: "[::ffff:7f00:1]:1514", canonical: "127.0.0.1:1514"},
		{name: "ipv4-mapped ipv6 wildcard unmaps to 0.0.0.0", raw: "[::ffff:0.0.0.0]:5514", canonical: "0.0.0.0:5514"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ap, err := ParseListenAddress(tc.raw)
			require.NoError(t, err)
			assert.Equal(t, tc.canonical, ap.String())
		})
	}
}

func TestParseListenAddress_Invalid(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		wantErr error
	}{
		{name: "empty", raw: "", wantErr: ErrMissingListenAddress},
		{name: "bare port", raw: ":514", wantErr: ErrInvalidListenAddress},
		{name: "hostname", raw: "localhost:514", wantErr: ErrInvalidListenAddress},
		{name: "fqdn hostname", raw: "syslog.example.com:1514", wantErr: ErrInvalidListenAddress},
		{name: "missing port ipv4", raw: "127.0.0.1", wantErr: ErrInvalidListenAddress},
		{name: "missing port ipv6", raw: "[::1]", wantErr: ErrInvalidListenAddress},
		{name: "unbracketed ipv6", raw: "::1:514", wantErr: ErrInvalidListenAddress},
		{name: "unbracketed ipv6 wildcard", raw: ":::514", wantErr: ErrInvalidListenAddress},
		{name: "bracketed ipv4", raw: "[127.0.0.1]:1514", wantErr: ErrInvalidListenAddress},
		{name: "ipv6 zone id", raw: "[fe80::1%eth0]:1514", wantErr: ErrInvalidListenAddress},
		{name: "ipv6 empty zone", raw: "[fe80::1%]:1514", wantErr: ErrInvalidListenAddress},
		{name: "port zero", raw: "127.0.0.1:0", wantErr: ErrInvalidListenAddress},
		{name: "port negative", raw: "127.0.0.1:-1", wantErr: ErrInvalidListenAddress},
		{name: "port plus sign", raw: "127.0.0.1:+514", wantErr: ErrInvalidListenAddress},
		{name: "port overflow", raw: "127.0.0.1:65536", wantErr: ErrInvalidListenAddress},
		{name: "port very large", raw: "127.0.0.1:999999", wantErr: ErrInvalidListenAddress},
		{name: "port leading zero", raw: "127.0.0.1:0514", wantErr: ErrInvalidListenAddress},
		{name: "port non numeric", raw: "127.0.0.1:syslog", wantErr: ErrInvalidListenAddress},
		{name: "port empty", raw: "127.0.0.1:", wantErr: ErrInvalidListenAddress},
		{name: "ipv4 leading zero first octet", raw: "010.0.0.1:1514", wantErr: ErrInvalidListenAddress},
		{name: "ipv4 leading zero last octet", raw: "127.0.0.01:1514", wantErr: ErrInvalidListenAddress},
		{name: "ipv4 double zero octet", raw: "00.0.0.0:1514", wantErr: ErrInvalidListenAddress},
		{name: "ipv4-mapped ipv6 leading zero", raw: "[::ffff:010.0.0.1]:1514", wantErr: ErrInvalidListenAddress},
		{name: "leading space", raw: " 127.0.0.1:1514", wantErr: ErrInvalidListenAddress},
		{name: "trailing space", raw: "127.0.0.1:1514 ", wantErr: ErrInvalidListenAddress},
		{name: "trailing newline", raw: "127.0.0.1:1514\n", wantErr: ErrInvalidListenAddress},
		{name: "vertical tab", raw: "127.0.0.1:\v1514", wantErr: ErrInvalidListenAddress},
		{name: "unicode nbsp", raw: "127.0.0.1:1514\u00a0", wantErr: ErrInvalidListenAddress},
		{name: "nul byte", raw: "127.0.0.1:1514\x00", wantErr: ErrInvalidListenAddress},
		{name: "dollar env ref", raw: "${env:ADDR}:1514", wantErr: ErrInvalidListenAddress},
		{name: "dollar in port", raw: "127.0.0.1:$1514", wantErr: ErrInvalidListenAddress},
		{name: "extra closing bracket", raw: "[::1]]:1514", wantErr: ErrInvalidListenAddress},
		{name: "extra colon", raw: "127.0.0.1:1514:1515", wantErr: ErrInvalidListenAddress},
		{name: "empty brackets", raw: "[]:1514", wantErr: ErrInvalidListenAddress},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseListenAddress(tc.raw)
			require.Error(t, err)
			assert.True(t, errors.Is(err, tc.wantErr), "expected error wrapping %v, got %v", tc.wantErr, err)
		})
	}
}

func TestConsolidateAddresses(t *testing.T) {
	mustParse := func(s string) netip.AddrPort {
		t.Helper()
		ap, err := ParseListenAddress(s)
		require.NoError(t, err)
		return ap
	}

	t.Run("empty returns nil", func(t *testing.T) {
		assert.Nil(t, ConsolidateAddresses(nil))
	})

	t.Run("deduplicates exact and ipv4-mapped ipv6", func(t *testing.T) {
		got := ConsolidateAddresses([]netip.AddrPort{
			mustParse("127.0.0.1:1514"),
			mustParse("[::ffff:127.0.0.1]:1514"),
			mustParse("[0:0::1]:1514"),
			mustParse("[::1]:1514"),
		})
		assert.Equal(t, []netip.AddrPort{
			mustParse("127.0.0.1:1514"),
			mustParse("[::1]:1514"),
		}, got)
	})

	t.Run("ipv4 wildcard subsumes specific ipv4 on same port only", func(t *testing.T) {
		orig := dualStackHost
		dualStackHost = true
		t.Cleanup(func() { dualStackHost = orig })

		got := ConsolidateAddresses([]netip.AddrPort{
			mustParse("127.0.0.1:1514"),
			mustParse("10.0.0.2:1514"),
			mustParse("0.0.0.0:1514"),
			mustParse("127.0.0.1:5514"),
		})
		assert.Equal(t, []netip.AddrPort{
			mustParse("0.0.0.0:1514"),
			mustParse("127.0.0.1:5514"),
		}, got)
	})

	t.Run("ipv4 wildcard plus specific ipv6 merges to dual-stack ipv6 wildcard on dual-stack hosts", func(t *testing.T) {
		orig := dualStackHost
		dualStackHost = true
		t.Cleanup(func() { dualStackHost = orig })

		got := ConsolidateAddresses([]netip.AddrPort{
			mustParse("127.0.0.1:1514"),
			mustParse("0.0.0.0:1514"),
			mustParse("[::1]:1514"),
			mustParse("127.0.0.1:5514"),
		})
		assert.Equal(t, []netip.AddrPort{
			mustParse("127.0.0.1:5514"),
			mustParse("[::]:1514"),
		}, got)
	})

	t.Run("ipv4 wildcard preserves specific ipv6 on non-dual-stack hosts", func(t *testing.T) {
		orig := dualStackHost
		dualStackHost = false
		t.Cleanup(func() { dualStackHost = orig })

		got := ConsolidateAddresses([]netip.AddrPort{
			mustParse("127.0.0.1:1514"),
			mustParse("10.0.0.2:1514"),
			mustParse("0.0.0.0:1514"),
			mustParse("[::1]:1514"),
			mustParse("127.0.0.1:5514"),
		})
		assert.Equal(t, []netip.AddrPort{
			mustParse("0.0.0.0:1514"),
			mustParse("127.0.0.1:5514"),
			mustParse("[::1]:1514"),
		}, got)
	})

	t.Run("ipv6 wildcard subsumes ipv6 and ipv4 on dual-stack hosts", func(t *testing.T) {
		orig := dualStackHost
		dualStackHost = true
		t.Cleanup(func() { dualStackHost = orig })

		got := ConsolidateAddresses([]netip.AddrPort{
			mustParse("127.0.0.1:1514"),
			mustParse("0.0.0.0:1514"),
			mustParse("[::1]:1514"),
			mustParse("[::]:1514"),
			mustParse("127.0.0.1:5514"),
		})
		assert.Equal(t, []netip.AddrPort{
			mustParse("127.0.0.1:5514"),
			mustParse("[::]:1514"),
		}, got)
	})

	t.Run("ipv6 wildcard subsumes only ipv6 on non-dual-stack hosts", func(t *testing.T) {
		orig := dualStackHost
		dualStackHost = false
		t.Cleanup(func() { dualStackHost = orig })

		got := ConsolidateAddresses([]netip.AddrPort{
			mustParse("127.0.0.1:1514"),
			mustParse("10.0.0.2:1514"),
			mustParse("0.0.0.0:1514"),
			mustParse("[::1]:1514"),
			mustParse("[::]:1514"),
		})
		assert.Equal(t, []netip.AddrPort{
			mustParse("0.0.0.0:1514"),
			mustParse("[::]:1514"),
		}, got)
	})

	t.Run("order independent", func(t *testing.T) {
		a := ConsolidateAddresses([]netip.AddrPort{
			mustParse("[::]:5514"),
			mustParse("127.0.0.1:5514"),
			mustParse("10.0.0.1:1514"),
			mustParse("0.0.0.0:1514"),
		})
		b := ConsolidateAddresses([]netip.AddrPort{
			mustParse("0.0.0.0:1514"),
			mustParse("10.0.0.1:1514"),
			mustParse("127.0.0.1:5514"),
			mustParse("[::]:5514"),
		})
		assert.Equal(t, a, b)
	})
}

func TestReceiverName(t *testing.T) {
	assert.Empty(t, ReceiverName(netip.AddrPort{}))

	apV4, err := ParseListenAddress("127.0.0.1:1514")
	require.NoError(t, err)
	assert.Equal(t, "googlecontrolplane_v4_127_0_0_1_1514", ReceiverName(apV4))

	apMapped, err := ParseListenAddress("[::ffff:127.0.0.1]:1514")
	require.NoError(t, err)
	assert.Equal(t, ReceiverName(apV4), ReceiverName(apMapped))

	apV6Loopback, err := ParseListenAddress("[::1]:1514")
	require.NoError(t, err)
	assert.Equal(t, "googlecontrolplane_v6_0_0_0_0_0_0_0_1_1514", ReceiverName(apV6Loopback))

	apV6Distinct, err := ParseListenAddress("[1::]:1514")
	require.NoError(t, err)
	assert.Equal(t, "googlecontrolplane_v6_1_0_0_0_0_0_0_0_1514", ReceiverName(apV6Distinct))
	assert.NotEqual(t, ReceiverName(apV6Loopback), ReceiverName(apV6Distinct))
}
