// Copyright 2026 Cloudbase Solutions SRL
//
//    Licensed under the Apache License, Version 2.0 (the "License"); you may
//    not use this file except in compliance with the License. You may obtain
//    a copy of the License at
//
//         http://www.apache.org/licenses/LICENSE-2.0
//
//    Unless required by applicable law or agreed to in writing, software
//    distributed under the License is distributed on an "AS IS" BASIS, WITHOUT
//    WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the
//    License for the specific language governing permissions and limitations
//    under the License.

//go:build !windows

package common

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func script(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "provider.sh")
	require.NoError(t, os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755)) //nolint:gosec // a test script must be executable
	return p
}

func TestExecGarbageCollectReturnsStdout(t *testing.T) {
	p := script(t, "/bin/cat >/dev/null\nprintf '{\"skipped\":1}'\n")
	out, err := ExecGarbageCollect(context.Background(), p, []byte("{}"), nil)
	require.NoError(t, err)
	require.Equal(t, `{"skipped":1}`, string(out))
}

// Endless stdout is cut at the cap and is an error, not an out-of-memory.
func TestExecGarbageCollectCapsStdout(t *testing.T) {
	p := script(t, "/usr/bin/head -c 9000000 /dev/zero\n")
	start := time.Now()
	out, err := ExecGarbageCollect(context.Background(), p, nil, nil)
	require.ErrorContains(t, err, "more than")
	require.Nil(t, out)
	require.Less(t, time.Since(start), 30*time.Second)
}

// Stdout of exactly the cap + 1 bytes is returned (the decoder refuses it).
func TestCappedBufferBoundary(t *testing.T) {
	killed := 0
	c := &cappedBuffer{limit: 6, onOver: func() { killed++ }}
	n, err := c.Write([]byte("abcd"))
	require.NoError(t, err)
	require.Equal(t, 4, n)
	require.False(t, c.over)
	n, err = c.Write([]byte("ef"))
	require.NoError(t, err)
	require.Equal(t, 2, n)
	require.False(t, c.over, "exactly the limit is not over it")
	require.Equal(t, 0, killed)
	n, err = c.Write([]byte("gh"))
	require.NoError(t, err)
	require.Equal(t, 2, n, "a write past the cap is swallowed, not failed")
	require.True(t, c.over)
	_, _ = c.Write([]byte("i"))
	require.Equal(t, 1, killed, "onOver fires once")
	require.Equal(t, "abcdef", c.buf.String())

	// A nil onOver is tolerated.
	d := &cappedBuffer{limit: 1}
	_, _ = d.Write([]byte("xy"))
	require.True(t, d.over)
	require.Equal(t, "x", d.buf.String())
}

func TestExecGarbageCollectCapsStderr(t *testing.T) {
	p := script(t, "i=0\nwhile [ $i -lt 400 ]; do printf 'eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee' >&2; i=$((i+1)); done\nexit 1\n")
	_, err := ExecGarbageCollect(context.Background(), p, nil, nil)
	require.Error(t, err)
	require.Less(t, len(err.Error()), 2*maxGarbageCollectStderr)
}

// On cancellation the whole process group dies: a grandchild holding the
// output pipes must not keep the call waiting for WaitDelay.
func TestExecGarbageCollectKillsTheProcessGroup(t *testing.T) {
	p := script(t, "/bin/sleep 60 &\nwait\n")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := ExecGarbageCollect(ctx, p, nil, nil)
	require.Error(t, err)
	require.Less(t, time.Since(start), garbageCollectWaitDelay-time.Second)
}
