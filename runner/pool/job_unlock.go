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
	"sync"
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
//
// Dead runners are recorded in the tally only for jobs in queued: rows of jobs
// that are no longer queued must not take tally slots.
func (r *basePoolManager) liveJobRunners(queued map[int64]struct{}) (*jobRunners, error) {
	instances, err := r.store.ListEntityInstances(r.ctx, r.entity)
	if err != nil {
		return nil, err
	}
	jr := &jobRunners{
		live:      make(map[int64]struct{}, len(instances)),
		exhausted: map[int64]int{},
	}
	rows := map[int64]int{}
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
			rows[jobID]++
			if _, ok := queued[jobID]; ok {
				r.deadRunners.record(jobID, instance.ID)
			}
		}
	}
	// The tally outlives the instance rows: runnerCleanup deletes errored
	// instances, which must not reset the back-off of a still-queued job.
	r.deadRunners.fill(jr.exhausted)
	// A job the tally refused (full) or lost still has its dead rows: never
	// let the tally lower the count below what the rows show now.
	for jobID, n := range rows {
		if n > jr.exhausted[jobID] {
			jr.exhausted[jobID] = n
		}
	}
	return jr, nil
}

const (
	// maxTalliedJobs bounds the number of jobs with a remembered tally.
	maxTalliedJobs = 1024
	// maxTalliedRunners bounds the runner IDs kept per job; unlockDelay already
	// saturates at jobLockFallback from the 7th dead runner.
	maxTalliedRunners = 7
)

// deadRunnerTally remembers, per workflow job, which runners died of exhausted
// create attempts, independently of whether their instance rows still exist.
// In memory only: lost whenever the basePoolManager is recreated (process
// restart, entity update that rebuilds the manager). Zero value is ready to use.
//
// Semantics worth knowing:
//   - Only jobs currently queued are recorded and kept, so the tally is bounded
//     by the queued set (and hard-capped, see maxTalliedJobs).
//   - A job that leaves the queue and is queued again under the same ID starts
//     over: its back-off restarts from zero.
//   - A job with history waits unlockDelay even if its latest runner was merely
//     deleted rather than errored (PR #7 re-provisioned such a job at once).
type deadRunnerTally struct {
	mux  sync.Mutex
	jobs map[int64]*talliedJob
}

type talliedJob struct {
	runners map[string]struct{}
}

// record notes that runnerID died serving jobID. Idempotent per runner ID.
func (t *deadRunnerTally) record(jobID int64, runnerID string) {
	t.mux.Lock()
	defer t.mux.Unlock()
	if t.jobs == nil {
		t.jobs = map[int64]*talliedJob{}
	}
	tj, ok := t.jobs[jobID]
	if !ok {
		// Full: refuse the NEW job instead of evicting an old one. The old
		// entries are the longest-stuck jobs, exactly the ones whose back-off
		// must not be lost (an eviction by age would pick them first). A
		// refused job simply gets no remembered back-off, as on PR #7.
		if len(t.jobs) >= maxTalliedJobs {
			return
		}
		tj = &talliedJob{runners: map[string]struct{}{}}
		t.jobs[jobID] = tj
	}
	if len(tj.runners) < maxTalliedRunners {
		tj.runners[runnerID] = struct{}{}
	}
}

// fill copies the tallies into dst.
func (t *deadRunnerTally) fill(dst map[int64]int) {
	t.mux.Lock()
	defer t.mux.Unlock()
	for id, tj := range t.jobs {
		dst[id] = len(tj.runners)
	}
}

// prune forgets every job not in keep (it left the queue or disappeared).
func (t *deadRunnerTally) prune(keep map[int64]struct{}) {
	t.mux.Lock()
	defer t.mux.Unlock()
	for id := range t.jobs {
		if _, ok := keep[id]; !ok {
			delete(t.jobs, id)
		}
	}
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
