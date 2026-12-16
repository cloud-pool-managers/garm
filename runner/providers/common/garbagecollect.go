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
	"fmt"
	"strings"

	garmErrors "github.com/cloudbase/garm-provider-common/errors"
	"github.com/cloudbase/garm/runner/common"
)

const (
	// MaxGarbageCollectOutput bounds the stdout document of a GarbageCollect
	// pass that GARM is willing to decode.
	MaxGarbageCollectOutput = 4 << 20
	// MaxGarbageCollectReaped bounds the number of reaped entries kept from
	// one pass (they are only logged); the rest is dropped.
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
// sent as an empty array, never as null. Marshalling a list of strings cannot
// fail, so there is no error to return.
func EncodeGarbageCollectRequest(known []string) []byte {
	if known == nil {
		known = []string{}
	}
	b, _ := json.Marshal(common.GarbageCollectRequest{KnownInstances: known})
	return b
}

// DecodeGarbageCollectResult decodes the stdout of a GarbageCollect pass.
// Input larger than MaxGarbageCollectOutput, trailing data after the JSON
// document, unknown shapes and a negative skipped count are refused; at most
// MaxGarbageCollectReaped entries are kept, with bounded string fields.
func DecodeGarbageCollectResult(out []byte) (common.GarbageCollectResult, error) {
	var res common.GarbageCollectResult
	if len(out) > MaxGarbageCollectOutput {
		return res, garmErrors.NewProviderError("garbage collect output too large (%d bytes)", len(out))
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	if err := dec.Decode(&res); err != nil {
		return common.GarbageCollectResult{}, garmErrors.NewProviderError("failed to decode garbage collect response: %s", err)
	}
	if dec.More() {
		return common.GarbageCollectResult{}, garmErrors.NewProviderError("trailing data after garbage collect response")
	}
	if res.Skipped < 0 {
		return common.GarbageCollectResult{}, garmErrors.NewProviderError("negative skipped count in garbage collect response")
	}
	if len(res.Reaped) > MaxGarbageCollectReaped {
		res.Reaped = res.Reaped[:MaxGarbageCollectReaped]
	}
	for i := range res.Reaped {
		r := &res.Reaped[i]
		r.Kind = clip(r.Kind)
		r.ID = clip(r.ID)
		r.Name = clip(r.Name)
		r.Reason = clip(r.Reason)
	}
	return res, nil
}

func clip(s string) string {
	if len(s) > maxReapedField {
		return strings.ToValidUTF8(s[:maxReapedField], "")
	}
	return s
}
