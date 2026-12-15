// Copyright 2022 Cloudbase Solutions SRL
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

package pool

import (
	commonParams "github.com/cloudbase/garm-provider-common/params"
	"github.com/cloudbase/garm/params"
)

// instanceServesJob reports whether an instance can still be expected to pick
// up the job it was created for. Instances being torn down never will, and an
// instance in error that exhausted its create attempts will not be retried by
// retryFailedInstancesForOnePool. An instance in error with attempts left is
// still live: it is retried, so the job must not be provisioned a second time.
func instanceServesJob(instance params.Instance) bool {
	switch instance.Status {
	case commonParams.InstancePendingDelete,
		commonParams.InstancePendingForceDelete,
		commonParams.InstanceDeleting,
		commonParams.InstanceDeleted:
		return false
	case commonParams.InstanceError:
		return instance.CreateAttempt < maxCreateAttempts
	}
	return true
}

// liveJobRunners returns the set of workflow job IDs that have a runner of this
// entity which can still serve them. It issues one query, so callers build it
// once per consumeQueuedJobs pass rather than once per job.
func (r *basePoolManager) liveJobRunners() (map[int64]struct{}, error) {
	instances, err := r.store.ListEntityInstances(r.ctx, r.entity)
	if err != nil {
		return nil, err
	}
	live := make(map[int64]struct{}, len(instances))
	for _, instance := range instances {
		jobID := jobIDFromLabels(instance.AditionalLabels)
		if jobID == 0 || !instanceServesJob(instance) {
			continue
		}
		live[jobID] = struct{}{}
	}
	return live, nil
}
