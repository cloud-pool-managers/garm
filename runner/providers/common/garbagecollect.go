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
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	garmErrors "github.com/cloudbase/garm-provider-common/errors"
	"github.com/cloudbase/garm/runner/common"
)

const (
	// MaxGarbageCollectOutput bounds the stdout document of a GarbageCollect
	// pass that GARM is willing to decode.
	MaxGarbageCollectOutput = 4 << 20
	// MaxGarbageCollectReaped bounds the number of reaped entries of one
	// pass (they are only logged); a document with more is refused.
	MaxGarbageCollectReaped = 10000
	// maxReapedField bounds each string of a reaped entry (bytes).
	maxReapedField = 1024
)

// GarbageCollectEnv returns the environment of a GarbageCollect invocation.
// There is no GARM_POOL_ID: the pass is controller-wide.
func GarbageCollectEnv(controllerID, configFile string, extra []string) []string {
	env := []string{
		fmt.Sprintf("GARM_COMMAND=%s", common.GarbageCollectCommand),
		fmt.Sprintf("GARM_CONTROLLER_ID=%s", controllerID),
		fmt.Sprintf("GARM_PROVIDER_CONFIG_FILE=%s", configFile),
	}
	return append(env, extra...)
}

// EncodeGarbageCollectRequest serialises the stdin document. A nil list is
// sent as an empty array, never as null, and the snapshot time is sent in
// UTC (RFC 3339). Marshalling strings and a time cannot fail for a year in
// [0, 9999], which the caller guarantees by taking the time from the clock.
func EncodeGarbageCollectRequest(req common.GarbageCollectRequest) []byte {
	if req.KnownInstances == nil {
		req.KnownInstances = []string{}
	}
	req.SnapshotTime = req.SnapshotTime.UTC()
	b, _ := json.Marshal(req)
	return b
}

// DecodeGarbageCollectResult decodes the stdout of a GarbageCollect pass.
// The document is read as a token stream so that a hostile document cannot
// allocate more than the bounded result: input larger than
// MaxGarbageCollectOutput, more than MaxGarbageCollectReaped entries,
// anything after the top-level value but whitespace, and a negative skipped
// count are refused. Unknown fields are tolerated and ignored.
func DecodeGarbageCollectResult(out []byte) (common.GarbageCollectResult, error) {
	var res common.GarbageCollectResult
	if len(out) > MaxGarbageCollectOutput {
		return res, garmErrors.NewProviderError("garbage collect output too large (%d bytes)", len(out))
	}
	// json.Unmarshal validates the whole document first (no allocation), so
	// anything after the top-level value but whitespace is refused here, and
	// unknown fields are ignored.
	var doc struct {
		Reaped  boundedReaped `json:"reaped"`
		Skipped int           `json:"skipped"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		return res, garmErrors.NewProviderError("failed to decode garbage collect response: %s", err)
	}
	if t := bytes.TrimSpace(out); len(t) == 0 || t[0] != '{' {
		return res, garmErrors.NewProviderError("failed to decode garbage collect response: not a JSON object")
	}
	if doc.Skipped < 0 {
		return res, garmErrors.NewProviderError("negative skipped count in garbage collect response")
	}
	res.Skipped = doc.Skipped
	res.Reaped = doc.Reaped
	for i := range res.Reaped {
		r := &res.Reaped[i]
		r.Kind = clip(r.Kind)
		r.ID = clip(r.ID)
		r.Name = clip(r.Name)
		r.Reason = clip(r.Reason)
	}
	return res, nil
}

// boundedReaped is the value of the "reaped" key: null or an array of
// objects. It is read as a token stream and refused as soon as it holds too
// many entries, so that a hostile document cannot make the decoder allocate
// more than the bounded result (4 MiB of "{}," would otherwise grow a
// multi-million entry slice).
type boundedReaped []common.ReapedObject

// UnmarshalJSON is called by encoding/json with a value it has already
// validated as JSON, so reading the delimiters cannot fail.
func (b *boundedReaped) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, _ := dec.Token()
	if tok == nil {
		*b = nil
		return nil
	}
	if d, ok := tok.(json.Delim); !ok || d != '[' {
		return errors.New("reaped is not an array")
	}
	var reaped []common.ReapedObject
	for dec.More() {
		if len(reaped) >= MaxGarbageCollectReaped {
			return fmt.Errorf("more than %d reaped entries", MaxGarbageCollectReaped)
		}
		var r common.ReapedObject
		if err := dec.Decode(&r); err != nil {
			return err
		}
		reaped = append(reaped, r)
	}
	// Copy so that the result does not retain the growth capacity of the
	// slice built while decoding.
	out := make(boundedReaped, len(reaped))
	copy(out, reaped)
	*b = out
	return nil
}

func clip(s string) string {
	if len(s) > maxReapedField {
		return strings.ToValidUTF8(s[:maxReapedField], "")
	}
	return s
}
