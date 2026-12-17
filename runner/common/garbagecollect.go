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
	"context"
	"time"
)

// GarbageCollectCommand is the GARM_COMMAND value of the orphan garbage
// collection pass. It is defined here and not in garm-provider-common, which
// is an upstream module this fork does not carry.
const GarbageCollectCommand = "GarbageCollect"

// GarbageCollectRequest is the JSON document written to the provider's stdin.
// KnownInstances holds the name of every runner GARM tracks, whatever its
// provider, status, entity, pool or scale set. SnapshotTime is taken BEFORE
// the instances are read: a runner created after it may be missing from
// KnownInstances while alive, so a provider must only reap objects created
// before SnapshotTime (and older than its own minimum age).
type GarbageCollectRequest struct {
	KnownInstances []string  `json:"known_instances"`
	SnapshotTime   time.Time `json:"snapshot_time"`
}

// ReapedObject describes one cloud object a GarbageCollect pass removed.
type ReapedObject struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// GarbageCollectResult is the JSON document the provider writes to stdout.
type GarbageCollectResult struct {
	Reaped  []ReapedObject `json:"reaped"`
	Skipped int            `json:"skipped"`
}

// GarbageCollector is implemented by providers that can run an orphan
// garbage collection pass. It is separate from Provider so that providers
// that cannot are not forced to implement it.
type GarbageCollector interface {
	// GarbageCollect asks the provider to remove the cloud objects it
	// created before req.SnapshotTime that are not accounted for by
	// req.KnownInstances.
	GarbageCollect(ctx context.Context, req GarbageCollectRequest) (GarbageCollectResult, error)
}
