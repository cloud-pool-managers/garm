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

package v010

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cloudbase/garm/config"
	"github.com/cloudbase/garm/params"
	"github.com/cloudbase/garm/runner/common"
)

func writeProviderScript(t *testing.T, dir, body string) string {
	t.Helper()
	p := filepath.Join(dir, "garm-external-provider")
	require.NoError(t, os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755)) //nolint:gosec // test script
	return p
}

func newGCProvider(t *testing.T, script string) (common.GarbageCollector, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script provider")
	}
	dir := t.TempDir()
	// The provider runs with a minimal environment: no PATH, so scripts use
	// shell builtins and absolute paths, and @DIR@ is the test directory.
	bin := writeProviderScript(t, dir, strings.ReplaceAll(script, "@DIR@", dir))
	cfg := &config.Provider{
		Name:         "os",
		ProviderType: params.ExternalProvider,
		External: config.External{
			InterfaceVersion:   common.Version010,
			ConfigFile:         filepath.Join(dir, "cfg.toml"),
			ProviderExecutable: bin,
			ExecTimeoutSeconds: 30,
		},
	}
	require.NoError(t, os.WriteFile(cfg.External.ConfigFile, []byte(""), 0o600))
	p, err := NewProvider(context.Background(), cfg, "ctrl-1")
	require.NoError(t, err)
	gc, ok := p.(common.GarbageCollector)
	require.True(t, ok)
	return gc, dir
}

func TestGarbageCollectRunsTheCommand(t *testing.T) {
	gc, dir := newGCProvider(t, `
printf '%s|%s|%s|%s|%s' "$GARM_COMMAND" "$GARM_CONTROLLER_ID" "$GARM_PROVIDER_CONFIG_FILE" "$GARM_INTERFACE_VERSION" "${GARM_POOL_ID-unset}" > "@DIR@/env"
/bin/cat > "@DIR@/stdin"
printf '{"reaped":[{"kind":"volume","id":"v1","name":"n","reason":"orphan"}],"skipped":2}'
`)
	res, err := gc.GarbageCollect(context.Background(), common.GarbageCollectRequest{
		KnownInstances: []string{"a", "b"},
		SnapshotTime:   time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC),
	})
	require.NoError(t, err)
	require.Len(t, res.Reaped, 1)
	require.Equal(t, 2, res.Skipped)

	env, err := os.ReadFile(filepath.Join(dir, "env"))
	require.NoError(t, err)
	require.Equal(t, "GarbageCollect|ctrl-1|"+filepath.Join(dir, "cfg.toml")+"|v0.1.0|unset", string(env))
	stdin, err := os.ReadFile(filepath.Join(dir, "stdin"))
	require.NoError(t, err)
	require.JSONEq(t, `{"known_instances":["a","b"],"snapshot_time":"2026-12-17T09:00:00Z"}`, string(stdin))
}

func TestGarbageCollectProviderFailure(t *testing.T) {
	gc, _ := newGCProvider(t, "echo boom >&2\nexit 3\n")
	_, err := gc.GarbageCollect(context.Background(), common.GarbageCollectRequest{})
	require.ErrorContains(t, err, "returned error")
}

// A provider that prints a valid result and then exits non-zero did not
// complete its pass: its output must not be trusted.
func TestGarbageCollectFailureWithValidStdoutIsAnError(t *testing.T) {
	gc, _ := newGCProvider(t, "printf '{\"reaped\":[],\"skipped\":0}'\nexit 3\n")
	res, err := gc.GarbageCollect(context.Background(), common.GarbageCollectRequest{})
	require.ErrorContains(t, err, "returned error")
	require.Empty(t, res.Reaped)
}

func TestGarbageCollectBadStdout(t *testing.T) {
	gc, _ := newGCProvider(t, "echo not-json\n")
	_, err := gc.GarbageCollect(context.Background(), common.GarbageCollectRequest{})
	require.Error(t, err)
}
