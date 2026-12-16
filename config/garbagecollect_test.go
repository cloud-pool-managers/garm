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

package config

import (
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/stretchr/testify/require"
)

func TestGarbageCollectIntervalDuration(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"":      0,
		"0":     0,
		"1m":    time.Minute,
		"15m":   15 * time.Minute,
		"1h30m": 90 * time.Minute,
	} {
		d, err := (&Provider{GarbageCollectInterval: in}).GarbageCollectIntervalDuration()
		require.NoError(t, err, in)
		require.Equal(t, want, d, in)
	}
	for _, in := range []string{"59s", "1s", "-5m", "abc", "15", "0s"} {
		_, err := (&Provider{GarbageCollectInterval: in}).GarbageCollectIntervalDuration()
		require.Error(t, err, in)
		require.ErrorContains(t, err, "garbage_collect_interval", in)
	}
	// A value that is not a duration reports the parse failure, not the bound.
	_, err := (&Provider{GarbageCollectInterval: "abc"}).GarbageCollectIntervalDuration()
	require.ErrorContains(t, err, "invalid duration")
	require.NotContains(t, err.Error(), "at least")
}

func TestProviderValidateRefusesBadGarbageCollectInterval(t *testing.T) {
	// The name check comes first and the external table is not valid here, so
	// only the interval check can produce this message.
	p := Provider{Name: "p", GarbageCollectInterval: "10s"}
	require.ErrorContains(t, p.Validate(), "garbage_collect_interval")
}

func TestGarbageCollectIntervalTOML(t *testing.T) {
	var cfg struct {
		Providers []Provider `toml:"provider"`
	}
	_, err := toml.Decode(`
[[provider]]
name = "os"
garbage_collect_interval = "15m"
`, &cfg)
	require.NoError(t, err)
	require.Len(t, cfg.Providers, 1)
	require.Equal(t, "15m", cfg.Providers[0].GarbageCollectInterval)
}
