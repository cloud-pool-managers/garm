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
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	commonParams "github.com/cloudbase/garm-provider-common/params"
	dbCommon "github.com/cloudbase/garm/database/common"
	garmTesting "github.com/cloudbase/garm/internal/testing"
	"github.com/cloudbase/garm/params"
)

// queueJob records a queued job in the database.
func (s *PoolStressTestSuite) queueJob(jobID int64) {
	job := params.Job{
		WorkflowJobID:   jobID,
		Action:          "queued",
		Status:          "queued",
		Labels:          []string{"self-hosted", "linux", "x64"},
		RepositoryName:  "test-repo",
		RepositoryOwner: "test-owner",
		RepoID:          garmTesting.Ptr(mustParseUUID(s.entity.ID)),
	}
	_, err := s.store.CreateOrUpdateJob(s.adminCtx, job)
	s.Require().NoError(err)
}

func (s *PoolStressTestSuite) consumeOnce() []params.Instance {
	s.syncJobsFromDB()
	s.Require().NoError(s.mgr.consumeQueuedJobs())
	instances, err := s.store.ListPoolInstances(s.adminCtx, s.pool.ID, false)
	s.Require().NoError(err)
	return instances
}

// TestLockedJobWithDeletedRunnerIsReprovisioned: the job is locked by us, its
// runner was deleted (provider failure). The next pass must create a new runner
// instead of waiting for the 10 minute unlock.
func (s *PoolStressTestSuite) TestLockedJobWithDeletedRunnerIsReprovisioned() {
	s.setupProviderMocks()
	s.queueJob(7001)

	first := s.consumeOnce()
	s.Require().Len(first, 1)

	s.Require().NoError(s.store.DeleteInstance(s.adminCtx, s.pool.ID, first[0].Name))

	second := s.consumeOnce()
	s.Require().Len(second, 1, "a replacement runner must be created without the 10 minute wait")
	s.NotEqual(first[0].Name, second[0].Name)
	s.Equal(int64(7001), jobIDFromLabels(second[0].AditionalLabels))

	job, err := s.store.GetJobByID(s.adminCtx, 7001)
	s.Require().NoError(err)
	s.Equal(s.mgr.ID(), job.LockedBy.String(), "job is locked again by us")
}

// TestLockedJobWithPendingRunnerIsNotDoubleProvisioned: the runner exists and
// is still pending, the job must not get a second runner.
func (s *PoolStressTestSuite) TestLockedJobWithPendingRunnerIsNotDoubleProvisioned() {
	s.setupProviderMocks()
	s.queueJob(7002)

	s.Require().Len(s.consumeOnce(), 1)
	for i := 0; i < 3; i++ {
		s.Len(s.consumeOnce(), 1, "pass %d must not add a runner", i)
	}
	job, err := s.store.GetJobByID(s.adminCtx, 7002)
	s.Require().NoError(err)
	s.NotEqual(uuid.Nil, job.LockedBy)
}

// TestLockedJobRunnerInErrorRetries: an errored runner with attempts left is
// retried by the failed-instance loop and so still serves the job; one that ran
// out of attempts does not and the job is reprovisioned.
func (s *PoolStressTestSuite) TestLockedJobRunnerInErrorRetries() {
	s.setupProviderMocks()
	s.queueJob(7003)

	first := s.consumeOnce()
	s.Require().Len(first, 1)

	_, err := s.store.ForceUpdateInstance(s.adminCtx, first[0].Name, params.UpdateInstanceParams{
		Status:        commonParams.InstanceError,
		CreateAttempt: 2,
	})
	s.Require().NoError(err)
	s.Len(s.consumeOnce(), 1, "errored runner with attempts left is still live")

	_, err = s.store.ForceUpdateInstance(s.adminCtx, first[0].Name, params.UpdateInstanceParams{
		Status:        commonParams.InstanceError,
		CreateAttempt: maxCreateAttempts,
	})
	s.Require().NoError(err)
	s.Len(s.consumeAged(time.Hour), 2, "runner out of attempts no longer serves the job")
}

// consumeAged is consumeOnce with every cached job's last lock/update age set
// to age, so the per-job delay can be exercised without sleeping.
func (s *PoolStressTestSuite) consumeAged(age time.Duration) []params.Instance {
	s.syncJobsFromDB()
	s.mgr.mux.Lock()
	for id, j := range s.mgr.jobs {
		j.UpdatedAt = time.Now().Add(-age)
		s.mgr.jobs[id] = j
	}
	s.mgr.mux.Unlock()
	s.Require().NoError(s.mgr.consumeQueuedJobs())
	instances, err := s.store.ListPoolInstances(s.adminCtx, s.pool.ID, false)
	s.Require().NoError(err)
	return instances
}

func (s *PoolStressTestSuite) exhaust(instances []params.Instance) {
	for _, inst := range instances {
		if inst.Status == commonParams.InstanceError && inst.CreateAttempt >= maxCreateAttempts {
			continue
		}
		_, err := s.store.ForceUpdateInstance(s.adminCtx, inst.Name, params.UpdateInstanceParams{
			Status:        commonParams.InstanceError,
			CreateAttempt: maxCreateAttempts,
		})
		s.Require().NoError(err)
	}
}

// TestAlwaysFailingProviderIsBoundedPerJob: a provider that fails every create
// must not let one job fill the pool. Passes without elapsed time add nothing;
// the delay doubles with each dead runner of the job.
func (s *PoolStressTestSuite) TestAlwaysFailingProviderIsBoundedPerJob() {
	s.setupProviderMocks()
	s.queueJob(7006)

	instances := s.consumeOnce()
	s.Require().Len(instances, 1)
	s.exhaust(instances)

	// Many passes at once: at most the first runner exists.
	for i := 0; i < 10; i++ {
		instances = s.consumeAged(5 * time.Second)
		s.Require().Len(instances, 1, "pass %d", i)
	}
	// Delay after 1 dead runner is 30s, after 2 it is 60s, after 3 it is 120s.
	for dead, age := range []time.Duration{31 * time.Second, 61 * time.Second, 121 * time.Second} {
		below := age - 5*time.Second
		s.Len(s.consumeAged(below), dead+1, "age %s is below the delay", below)
		instances = s.consumeAged(age)
		s.Require().Len(instances, dead+2, "age %s reaches the delay", age)
		s.exhaust(instances)
	}
}

// TestBackoffSurvivesRunnerCleanup: runnerCleanup deletes errored instances; the
// per-job tally must not drop back to zero with them.
func (s *PoolStressTestSuite) TestBackoffSurvivesRunnerCleanup() {
	s.setupProviderMocks()
	s.queueJob(7010)

	instances := s.consumeOnce()
	s.Require().Len(instances, 1)
	s.exhaust(instances)
	instances = s.consumeAged(31 * time.Second) // 1 dead -> 30s delay reached
	s.Require().Len(instances, 2)
	s.exhaust(instances)
	s.Require().Len(s.consumeAged(5*time.Second), 2, "2 dead runners: 60s delay not reached")

	for _, inst := range instances { // runnerCleanup
		s.Require().NoError(s.store.DeleteInstance(s.adminCtx, s.pool.ID, inst.Name))
	}
	got := s.consumeAged(5 * time.Second)
	s.Require().Len(got, 0, "tally must survive the deletion of the dead runners")
	s.Require().Len(s.consumeAged(61*time.Second), 1, "60s delay reached")
}

func (s *PoolStressTestSuite) TestDeadRunnerTallyIsBoundedAndPruned() {
	var t deadRunnerTally
	for i := int64(0); i < 5*maxTalliedJobs; i++ {
		t.record(i, "a")
	}
	s.LessOrEqual(len(t.jobs), maxTalliedJobs)
	t = deadRunnerTally{}
	for i := 0; i < 100; i++ {
		t.record(-1, string(rune('a'+i%26))+string(rune('A'+i/26)))
	}
	s.LessOrEqual(len(t.jobs[-1].runners), maxTalliedRunners)
	t.prune(map[int64]struct{}{-1: {}})
	s.Len(t.jobs, 1)
}

// TestLockedJobNotQueuedInDBIsNotUnlocked: the in-memory job is stale (queued)
// but the database says it moved on; no runner is provisioned for it.
func (s *PoolStressTestSuite) TestLockedJobNotQueuedInDBIsNotUnlocked() {
	s.setupProviderMocks()
	s.queueJob(7007)

	first := s.consumeOnce()
	s.Require().Len(first, 1)
	s.Require().NoError(s.store.DeleteInstance(s.adminCtx, s.pool.ID, first[0].Name))

	s.syncJobsFromDB() // cache still says queued
	dbJob, err := s.store.GetJobByID(s.adminCtx, 7007)
	s.Require().NoError(err)
	dbJob.Status = string(params.JobStatusCompleted)
	dbJob.Action = "completed"
	_, err = s.store.CreateOrUpdateJob(s.adminCtx, dbJob)
	s.Require().NoError(err)

	s.Require().NoError(s.mgr.consumeQueuedJobs())
	instances, err := s.store.ListPoolInstances(s.adminCtx, s.pool.ID, false)
	s.Require().NoError(err)
	s.Empty(instances)
}

// TestInstanceServesJob pins the liveness of every instance status, on both
// sides of the create-attempt limit.
func TestInstanceServesJob(t *testing.T) {
	statuses := map[commonParams.InstanceStatus]bool{
		commonParams.InstanceRunning:            true,
		commonParams.InstanceStopped:            true,
		commonParams.InstanceError:              false, // at the limit; see below
		commonParams.InstancePendingDelete:      false,
		commonParams.InstancePendingForceDelete: false,
		commonParams.InstanceDeleting:           false,
		commonParams.InstanceDeleted:            false,
		commonParams.InstancePendingCreate:      true,
		commonParams.InstanceCreating:           true,
		commonParams.InstanceStatusUnknown:      true,
	}
	for status, liveAtLimit := range statuses {
		for _, attempt := range []int{maxCreateAttempts - 1, maxCreateAttempts} {
			want := liveAtLimit
			if status == commonParams.InstanceError {
				want = attempt < maxCreateAttempts
			}
			got := instanceServesJob(params.Instance{Status: status, CreateAttempt: attempt})
			if got != want {
				t.Errorf("status %s attempt %d: got %v, want %v", status, attempt, got, want)
			}
		}
	}
}

// TestJobRunnersUnlockDelay pins the growth and the cap of the per-job delay.
func TestJobRunnersUnlockDelay(t *testing.T) {
	jr := &jobRunners{exhausted: map[int64]int{1: 1, 2: 2, 3: 3, 4: 5, 5: 6, 6: 7, 7: 1000}}
	want := map[int64]time.Duration{
		0: 0,
		1: 30 * time.Second,
		2: time.Minute,
		3: 2 * time.Minute,
		4: 8 * time.Minute,
		5: 10 * time.Minute,
		6: 10 * time.Minute,
		7: 10 * time.Minute,
	}
	for id, d := range want {
		if got := jr.unlockDelay(id); got != d {
			t.Errorf("job %d: got %s, want %s", id, got, d)
		}
	}
}

// TestJobIDFromLabelsNeedsEquals: only "in_response_to_job=<id>" is a job label.
func TestJobIDFromLabelsNeedsEquals(t *testing.T) {
	if got := jobIDFromLabels([]string{"in_response_to_job=42"}); got != 42 {
		t.Errorf("got %d", got)
	}
	for _, l := range []string{"in_response_to_job42", "in_response_to_jobX=42", "in_response_to_job"} {
		if got := jobIDFromLabels([]string{l}); got != 0 {
			t.Errorf("%q: got %d, want 0", l, got)
		}
	}
}

// failingListStore makes ListEntityInstances fail.
type failingListStore struct {
	dbCommon.Store
}

func (failingListStore) ListEntityInstances(_ context.Context, _ params.ForgeEntity) ([]params.Instance, error) {
	return nil, errors.New("list failed")
}

// TestLockedJobKeptWhenInstanceListFails: if we cannot tell whether a runner
// exists, the job stays locked (the 10 minute fallback applies) and no runner
// is added.
func (s *PoolStressTestSuite) TestLockedJobKeptWhenInstanceListFails() {
	s.setupProviderMocks()
	s.queueJob(7005)

	first := s.consumeOnce()
	s.Require().Len(first, 1)
	s.Require().NoError(s.store.DeleteInstance(s.adminCtx, s.pool.ID, first[0].Name))

	s.mgr.store = failingListStore{Store: s.store}
	s.syncJobsFromDB()
	s.Require().NoError(s.mgr.consumeQueuedJobs())
	s.mgr.store = s.store

	instances, err := s.store.ListPoolInstances(s.adminCtx, s.pool.ID, false)
	s.Require().NoError(err)
	s.Empty(instances)
	job, err := s.store.GetJobByID(s.adminCtx, 7005)
	s.Require().NoError(err)
	s.Equal(s.mgr.ID(), job.LockedBy.String(), "job stays locked")
}

// failingJobStore makes GetJobByID or UnlockJob fail.
type failingJobStore struct {
	dbCommon.Store
	failGet, failUnlock bool
}

func (f failingJobStore) GetJobByID(ctx context.Context, id int64) (params.Job, error) {
	if f.failGet {
		return params.Job{}, errors.New("get failed")
	}
	return f.Store.GetJobByID(ctx, id)
}

func (f failingJobStore) UnlockJob(ctx context.Context, id int64, entityID string) error {
	if f.failUnlock {
		return errors.New("unlock failed")
	}
	return f.Store.UnlockJob(ctx, id, entityID)
}

// keptWhenStoreFails: if the job cannot be re-read or
// unlocked, it stays locked and no runner is added.
func (s *PoolStressTestSuite) keptWhenStoreFails(jobID int64, wrap failingJobStore) {
	s.setupProviderMocks()
	s.queueJob(jobID)
	first := s.consumeOnce()
	s.Require().Len(first, 1)
	s.Require().NoError(s.store.DeleteInstance(s.adminCtx, s.pool.ID, first[0].Name))

	wrap.Store = s.store
	s.mgr.store = wrap
	s.syncJobsFromDB()
	s.Require().NoError(s.mgr.consumeQueuedJobs())
	s.mgr.store = s.store

	instances, err := s.store.ListPoolInstances(s.adminCtx, s.pool.ID, false)
	s.Require().NoError(err)
	s.Empty(instances)
	job, err := s.store.GetJobByID(s.adminCtx, jobID)
	s.Require().NoError(err)
	s.Equal(s.mgr.ID(), job.LockedBy.String(), "job stays locked")
}

// TestLockedJobKeptWhenJobReadFails also asserts the failure is logged: a zero
// job is not queued either, so the log is the only trace of the read error.
func (s *PoolStressTestSuite) TestLockedJobKeptWhenJobReadFails() {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	s.keptWhenStoreFails(7010, failingJobStore{failGet: true})
	s.Contains(buf.String(), "could not read job before unlocking it")
}

func (s *PoolStressTestSuite) TestLockedJobKeptWhenUnlockFails() {
	s.keptWhenStoreFails(7011, failingJobStore{failUnlock: true})
}

// TestLockedJobRunnerPendingDeleteIsReprovisioned: a runner being torn down
// will never pick up the job.
func (s *PoolStressTestSuite) TestLockedJobRunnerPendingDeleteIsReprovisioned() {
	s.setupProviderMocks()
	s.queueJob(7004)

	first := s.consumeOnce()
	s.Require().Len(first, 1)
	_, err := s.store.UpdateInstance(s.adminCtx, first[0].Name, params.UpdateInstanceParams{
		Status: commonParams.InstancePendingDelete,
	})
	s.Require().NoError(err)
	s.Len(s.consumeOnce(), 2)
}
