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
	"context"
	"errors"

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
	s.Len(s.consumeOnce(), 2, "runner out of attempts no longer serves the job")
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
