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
	"log/slog"
	"time"

	commonParams "github.com/cloudbase/garm-provider-common/params"
	"github.com/cloudbase/garm/params"
)

const (
	// exhaustedRunnerBaseDelay is the minimum time since a job's last lock
	// before it is re-provisioned after ONE of its runners ran out of create
	// attempts. It doubles with every further dead runner of the same job and is
	// capped at jobLockFallback, so a provider that always fails cannot make one
	// job consume the pool.
	exhaustedRunnerBaseDelay = 30 * time.Second
	// jobLockFallback is the age at which any lock we hold is dropped.
	jobLockFallback = 10 * time.Minute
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

// jobRunners is the runner state of one entity, by workflow job ID.
type jobRunners struct {
	// live holds jobs with at least one runner that can still serve them.
	live map[int64]struct{}
	// exhausted counts, per job, the runners in error with no attempts left.
	exhausted map[int64]int
}

// unlockDelay is how old a job's last lock must be before it is re-provisioned.
// Zero when no runner of the job died of exhausted attempts (runner gone or
// being deleted: reprovision at once).
func (j *jobRunners) unlockDelay(jobID int64) time.Duration {
	n := j.exhausted[jobID]
	if n == 0 {
		return 0
	}
	if n > 6 { // 30s << 5 = 16m already exceeds the cap; also avoids overflow
		return jobLockFallback
	}
	return min(exhaustedRunnerBaseDelay<<(n-1), jobLockFallback)
}

// liveJobRunners lists the entity's runners once, so callers build it once per
// consumeQueuedJobs pass rather than once per job.
func (r *basePoolManager) liveJobRunners() (*jobRunners, error) {
	instances, err := r.store.ListEntityInstances(r.ctx, r.entity)
	if err != nil {
		return nil, err
	}
	jr := &jobRunners{
		live:      make(map[int64]struct{}, len(instances)),
		exhausted: map[int64]int{},
	}
	for _, instance := range instances {
		jobID := jobIDFromLabels(instance.AditionalLabels)
		if jobID == 0 {
			continue
		}
		if instanceServesJob(instance) {
			jr.live[jobID] = struct{}{}
			continue
		}
		if instance.Status == commonParams.InstanceError {
			jr.exhausted[jobID]++
		}
	}
	return jr, nil
}

// releaseOrphanedJob unlocks a job we locked whose runner no longer exists, so
// it is reconsidered in the same pass. It returns true if the job was unlocked.
// The job must still be queued in the database: the in-memory copy may be stale.
func (r *basePoolManager) releaseOrphanedJob(job params.Job, jr *jobRunners) bool {
	if _, ok := jr.live[job.WorkflowJobID]; ok {
		return false
	}
	if time.Since(job.UpdatedAt) < jr.unlockDelay(job.WorkflowJobID) {
		return false
	}
	dbJob, err := r.store.GetJobByID(r.ctx, job.WorkflowJobID)
	if err != nil {
		slog.With(slog.Any("error", err)).ErrorContext(
			r.ctx, "could not read job before unlocking it", "job_id", job.WorkflowJobID)
		return false
	}
	if params.JobStatus(dbJob.Status) != params.JobStatusQueued {
		return false
	}
	if err := r.store.UnlockJob(r.ctx, job.WorkflowJobID, r.ID()); err != nil {
		slog.With(slog.Any("error", err)).ErrorContext(
			r.ctx, "failed to unlock job whose runner is gone",
			"job_id", job.WorkflowJobID)
		return false
	}
	slog.InfoContext(
		r.ctx, "job locked by us has no live runner; unlocked for reconsideration",
		"job_id", job.WorkflowJobID)
	return true
}
