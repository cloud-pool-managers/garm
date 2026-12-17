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

package common

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"time"
)

const (
	// maxGarbageCollectStderr bounds the stderr kept (and logged) from a
	// GarbageCollect run; the rest is discarded.
	maxGarbageCollectStderr = 64 << 10
	// garbageCollectWaitDelay bounds how long Wait lingers on the output
	// pipes after the process was killed (a grandchild may hold them open).
	garbageCollectWaitDelay = 5 * time.Second
)

// cappedBuffer keeps at most limit bytes and drops the rest. The first write
// past the limit calls onOver. It is written by one goroutine only (the one
// os/exec starts per stream) and read after Wait returns.
type cappedBuffer struct {
	buf    bytes.Buffer
	limit  int
	over   bool
	onOver func()
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	room := c.limit - c.buf.Len()
	c.buf.Write(p[:min(len(p), room)])
	if len(p) > room && !c.over {
		c.over = true
		if c.onOver != nil {
			c.onOver()
		}
	}
	return len(p), nil
}

// ExecGarbageCollect runs the provider binary for a GarbageCollect pass. Unlike
// the vendored exec helper it never buffers more than MaxGarbageCollectOutput+1
// bytes of stdout (reaching the cap kills the process and is an error) nor more
// than 64 KiB of stderr, bounds the wait on the output pipes, and on
// cancellation kills the whole process group where the platform has one.
func ExecGarbageCollect(ctx context.Context, providerBin string, stdinData []byte, environ []string) ([]byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	stdout := &cappedBuffer{limit: MaxGarbageCollectOutput + 1, onOver: cancel}
	stderr := &cappedBuffer{limit: maxGarbageCollectStderr}
	c := exec.CommandContext(ctx, providerBin)
	c.Env = environ
	c.Stdin = bytes.NewReader(stdinData)
	c.Stdout = stdout
	c.Stderr = stderr
	c.WaitDelay = garbageCollectWaitDelay
	killProcessGroupOnCancel(c)

	err := c.Run()
	if stdout.over {
		return nil, fmt.Errorf("provider binary wrote more than %d bytes of output", MaxGarbageCollectOutput)
	}
	if err != nil {
		return nil, fmt.Errorf("provider binary failed: %w; stderr: %q", err, stderr.buf.String())
	}
	return stdout.buf.Bytes(), nil
}
