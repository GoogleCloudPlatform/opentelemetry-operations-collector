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
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDefaultCheckBindPermission_Linux(t *testing.T) {
	origRead := readUnprivilegedPortStartFunc
	origCap := hasCapNetBindServiceFunc
	t.Cleanup(func() {
		readUnprivilegedPortStartFunc = origRead
		hasCapNetBindServiceFunc = origCap
	})

	t.Run("unprivileged port allowed without cap", func(t *testing.T) {
		readUnprivilegedPortStartFunc = func() (int, bool) { return 1024, true }
		hasCapNetBindServiceFunc = func() (bool, bool) { return false, true }

		assert.NoError(t, defaultCheckBindPermission(1024))
		assert.NoError(t, defaultCheckBindPermission(1514))
		assert.NoError(t, defaultCheckBindPermission(65535))
	})

	t.Run("privileged port denied without cap", func(t *testing.T) {
		readUnprivilegedPortStartFunc = func() (int, bool) { return 1024, true }
		hasCapNetBindServiceFunc = func() (bool, bool) { return false, true }

		err := defaultCheckBindPermission(514)
		require.Error(t, err)
		assert.True(t, errors.Is(err, ErrPrivilegedPortPermissionDenied))

		err = defaultCheckBindPermission(1023)
		require.Error(t, err)
		assert.True(t, errors.Is(err, ErrPrivilegedPortPermissionDenied))
	})

	t.Run("privileged port allowed with CAP_NET_BIND_SERVICE", func(t *testing.T) {
		readUnprivilegedPortStartFunc = func() (int, bool) { return 1024, true }
		hasCapNetBindServiceFunc = func() (bool, bool) { return true, true }

		assert.NoError(t, defaultCheckBindPermission(514))
		assert.NoError(t, defaultCheckBindPermission(1))
	})

	t.Run("sysctl zero allows all ports without cap", func(t *testing.T) {
		readUnprivilegedPortStartFunc = func() (int, bool) { return 0, true }
		hasCapNetBindServiceFunc = func() (bool, bool) { return false, true }

		assert.NoError(t, defaultCheckBindPermission(1))
		assert.NoError(t, defaultCheckBindPermission(514))
	})

	t.Run("sysctl above 65535 treats all ports as privileged", func(t *testing.T) {
		readUnprivilegedPortStartFunc = func() (int, bool) { return 65536, true }
		hasCapNetBindServiceFunc = func() (bool, bool) { return false, true }

		err := defaultCheckBindPermission(65535)
		require.Error(t, err)
		assert.True(t, errors.Is(err, ErrPrivilegedPortPermissionDenied))
	})

	t.Run("fails open when proc sysctl unreadable", func(t *testing.T) {
		readUnprivilegedPortStartFunc = func() (int, bool) { return 0, false }
		hasCapNetBindServiceFunc = func() (bool, bool) { return false, true }

		assert.NoError(t, defaultCheckBindPermission(514))
	})

	t.Run("fails open when capget unavailable", func(t *testing.T) {
		readUnprivilegedPortStartFunc = func() (int, bool) { return 1024, true }
		hasCapNetBindServiceFunc = func() (bool, bool) { return false, false }

		assert.NoError(t, defaultCheckBindPermission(514))
	})
}

func TestReadUnprivilegedPortStartAndCapget_RealKernel(t *testing.T) {
	// Smoke test that real Linux kernel helpers succeed cleanly without panicking.
	_, _ = readUnprivilegedPortStart()
	_, ok := hasCapNetBindService()
	assert.True(t, ok, "expected unix.Capget to succeed on Linux")
}
