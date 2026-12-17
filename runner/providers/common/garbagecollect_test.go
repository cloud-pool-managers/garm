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
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/cloudbase/garm/runner/common"
)

func TestEncodeGarbageCollectRequest(t *testing.T) {
	at := time.Date(2026, 12, 17, 11, 0, 0, 0, time.FixedZone("x", 3600))
	b := EncodeGarbageCollectRequest(common.GarbageCollectRequest{KnownInstances: []string{"a", "b"}, SnapshotTime: at})
	require.JSONEq(t, `{"known_instances":["a","b"],"snapshot_time":"2026-12-17T10:00:00Z"}`, string(b))

	b = EncodeGarbageCollectRequest(common.GarbageCollectRequest{SnapshotTime: at})
	require.JSONEq(t, `{"known_instances":[],"snapshot_time":"2026-12-17T10:00:00Z"}`, string(b))
}

func TestGarbageCollectEnv(t *testing.T) {
	env := GarbageCollectEnv("ctrl", "/etc/p.toml", []string{"GARM_INTERFACE_VERSION=v0.1.1"})
	require.Equal(t, []string{
		"GARM_COMMAND=GarbageCollect",
		"GARM_CONTROLLER_ID=ctrl",
		"GARM_PROVIDER_CONFIG_FILE=/etc/p.toml",
		"GARM_INTERFACE_VERSION=v0.1.1",
	}, env)
	for _, e := range env {
		require.False(t, strings.HasPrefix(e, "GARM_POOL_ID="))
	}
}

func TestDecodeGarbageCollectResult(t *testing.T) {
	res, err := DecodeGarbageCollectResult([]byte(`{"reaped":[{"kind":"volume","id":"v1","name":"n","reason":"orphan"}],"skipped":3}`))
	require.NoError(t, err)
	require.Len(t, res.Reaped, 1)
	require.Equal(t, "volume", res.Reaped[0].Kind)
	require.Equal(t, 3, res.Skipped)

	res, err = DecodeGarbageCollectResult([]byte(`{"reaped":[],"skipped":0}`))
	require.NoError(t, err)
	require.Empty(t, res.Reaped)

	for name, c := range map[string]struct{ in, want string }{
		"empty":       {``, "failed to decode"},
		"garbage":     {`not json`, "failed to decode"},
		"array":       {`[]`, "failed to decode"},
		"trailing":    {`{"reaped":[],"skipped":0} {"x":1}`, "failed to decode"},
		"extra }":     {`{"reaped":[],"skipped":0}}`, "failed to decode"},
		"extra ]x":    {`{"reaped":[],"skipped":0}]x`, "failed to decode"},
		"junk":        {`{"reaped":[],"skipped":0}x`, "failed to decode"},
		"null":        {`null`, "not a JSON object"},
		"negative":    {`{"reaped":[],"skipped":-1}`, "negative skipped"},
		"wrong type":  {`{"reaped":"x","skipped":0}`, "reaped is not an array"},
		"object":      {`{"reaped":{},"skipped":0}`, "reaped is not an array"},
		"bad entry":   {`{"reaped":[1],"skipped":0}`, "cannot unmarshal"},
		"bad skipped": {`{"reaped":[],"skipped":"x"}`, "cannot unmarshal"},
		"truncated":   {`{"reaped":[{"kind":"v"`, "failed to decode"},
	} {
		_, err := DecodeGarbageCollectResult([]byte(c.in))
		require.ErrorContains(t, err, c.want, name)
	}
}

func TestDecodeGarbageCollectResultOutputSizeBoundary(t *testing.T) {
	doc := []byte(`{"skipped":3}`)
	atLimit := append(doc[:len(doc):len(doc)], bytes.Repeat([]byte(" "), MaxGarbageCollectOutput-len(doc))...)
	require.Len(t, atLimit, MaxGarbageCollectOutput)
	res, err := DecodeGarbageCollectResult(atLimit)
	require.NoError(t, err)
	require.Equal(t, 3, res.Skipped)

	_, err = DecodeGarbageCollectResult(append(atLimit, ' '))
	require.ErrorContains(t, err, "too large")
}

// Unknown fields and surrounding whitespace are tolerated.
func TestDecodeGarbageCollectResultToleratesUnknownFieldsAndWhitespace(t *testing.T) {
	res, err := DecodeGarbageCollectResult([]byte(" \n{\"extra\":{\"a\":[1,2]},\"skipped\":4,\"reaped\":null}\n\t "))
	require.NoError(t, err)
	require.Equal(t, 4, res.Skipped)
	require.Empty(t, res.Reaped)
}

// 4 MiB of empty entries must be refused after 10000 of them, without
// allocating anything close to the size of the document in structs.
func TestDecodeGarbageCollectResultDoesNotAmplify(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`{"reaped":[`)
	for sb.Len() < MaxGarbageCollectOutput-20 {
		sb.WriteString(`{},`)
	}
	sb.WriteString(`{}],"skipped":0}`)
	in := []byte(sb.String())
	require.LessOrEqual(t, len(in), MaxGarbageCollectOutput)
	allocs := testing.AllocsPerRun(1, func() {
		_, err := DecodeGarbageCollectResult(in)
		require.Error(t, err)
	})
	require.Less(t, allocs, float64(10*MaxGarbageCollectReaped))
}

func TestClipBoundary(t *testing.T) {
	short := "abc"
	require.Equal(t, short, clip(short))
	at := strings.Repeat("a", maxReapedField)
	require.Equal(t, at, clip(at))
	over := strings.Repeat("a", maxReapedField+1)
	require.Equal(t, at, clip(over))
	require.Equal(t, "", clip(""))
}

func TestDecodeGarbageCollectResultBounds(t *testing.T) {
	_, err := DecodeGarbageCollectResult(make([]byte, MaxGarbageCollectOutput+1))
	require.Error(t, err)

	var sb strings.Builder
	sb.WriteString(`{"reaped":[`)
	for i := 0; i < MaxGarbageCollectReaped+5; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(`{"kind":"k"}`)
	}
	sb.WriteString(`],"skipped":0}`)
	_, err = DecodeGarbageCollectResult([]byte(sb.String()))
	require.ErrorContains(t, err, "reaped entries")

	// Exactly the maximum is accepted.
	sb.Reset()
	sb.WriteString(`{"reaped":[`)
	for i := 0; i < MaxGarbageCollectReaped; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(`{"kind":"k"}`)
	}
	sb.WriteString(`],"skipped":0}`)
	res, err := DecodeGarbageCollectResult([]byte(sb.String()))
	require.NoError(t, err)
	require.Len(t, res.Reaped, MaxGarbageCollectReaped)
	require.Equal(t, len(res.Reaped), cap(res.Reaped), "the kept slice must not retain decoding capacity")

	long := strings.Repeat("é", 2000)
	res, err = DecodeGarbageCollectResult([]byte(`{"reaped":[{"kind":"` + long + `"}],"skipped":0}`))
	require.NoError(t, err)
	require.LessOrEqual(t, len(res.Reaped[0].Kind), maxReapedField)
	require.True(t, utf8.ValidString(res.Reaped[0].Kind))
}

// FuzzDecodeGarbageCollectResult feeds the provider's stdout decoder
// arbitrary bytes: it must never panic and must honour its bounds. The
// corpus is committed under testdata/fuzz.
func FuzzDecodeGarbageCollectResult(f *testing.F) {
	f.Add([]byte(`{"reaped":[{"kind":"volume","id":"v","name":"n","reason":"r"}],"skipped":1}`))
	f.Add([]byte(`{"reaped":null,"skipped":0}`))
	f.Add([]byte(`{}`))
	f.Add([]byte(`{"reaped":[],"skipped":-5}`))
	f.Add([]byte(`{"reaped":[{"kind":"\ud800"}],"skipped":0}`))
	f.Add([]byte(`[[[[[[[[[[`))
	f.Add([]byte(`{"reaped":[],"skipped":0}trailing`))
	f.Add([]byte(`{"reaped":[],"skipped":0}}`))
	f.Add([]byte(`{"reaped":[],"skipped":0}]x`))
	f.Add([]byte(`{"reaped":[{},{},{}],"extra":[{"a":1}],"skipped":2}`))
	f.Fuzz(func(t *testing.T, in []byte) {
		res, err := DecodeGarbageCollectResult(in)
		if err != nil {
			return
		}
		if res.Skipped < 0 || len(res.Reaped) > MaxGarbageCollectReaped {
			t.Fatalf("bounds violated: %+v", res)
		}
		for _, r := range res.Reaped {
			for _, s := range []string{r.Kind, r.ID, r.Name, r.Reason} {
				if len(s) > maxReapedField || !utf8.ValidString(s) {
					t.Fatalf("field bound violated: %q", s)
				}
			}
		}
	})
}
