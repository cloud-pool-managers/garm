package pool

import (
	"fmt"
	"time"

	"github.com/google/uuid"

	commonParams "github.com/cloudbase/garm-provider-common/params"
	"github.com/cloudbase/garm/cache"
	"github.com/cloudbase/garm/params"
)

// TestTallyIgnoresNonQueuedJobs: errored rows of jobs that are not queued must
// not take tally slots.
func (s *PoolStressTestSuite) TestTallyIgnoresNonQueuedJobs() {
	s.setupProviderMocks()
	s.queueJob(7201)
	s.queueJob(7202)
	insts := s.consumeOnce()
	s.Require().Len(insts, 2)
	s.exhaust(insts)
	// 7202 completes elsewhere; 7201 stays queued and locked by us.
	_, err := s.store.CreateOrUpdateJob(s.adminCtx, params.Job{WorkflowJobID: 7202, Action: "completed", Status: "completed"})
	s.Require().NoError(err)
	s.consumeAged(5 * time.Second)
	s.mgr.deadRunners.mux.Lock()
	defer s.mgr.deadRunners.mux.Unlock()
	_, has := s.mgr.deadRunners.jobs[7202]
	s.False(has, "non-queued job 7202 must not be in the tally")
	_, has = s.mgr.deadRunners.jobs[7201]
	s.True(has, "queued job 7201 is tallied")
}

// TestTallyKeepsSaturatedStuckJobWhenFull: a full tally must not evict the
// longest-stuck job.
func (s *PoolStressTestSuite) TestTallyKeepsSaturatedStuckJobWhenFull() {
	var t deadRunnerTally
	const stuck = int64(1)
	for i := 0; i < maxTalliedRunners; i++ {
		t.record(stuck, fmt.Sprintf("r%d", i))
	}
	for pass := 0; pass < 2; pass++ {
		t.prune(map[int64]struct{}{stuck: {}})
		t.record(stuck, "r0")
		for j := int64(0); j < maxTalliedJobs; j++ {
			t.record(1000+j, "x")
		}
	}
	jr := &jobRunners{exhausted: map[int64]int{}}
	t.fill(jr.exhausted)
	s.Equal(jobLockFallback, jr.unlockDelay(stuck), "stuck job must keep its back-off")
}

// TestBackoffHeldWithManyDeadRowsOfOtherJobs: end to end, a stuck job keeps its
// back-off while the entity holds 1024 errored rows of non-queued jobs.
func (s *PoolStressTestSuite) TestBackoffHeldWithManyDeadRowsOfOtherJobs() {
	s.setupProviderMocks()
	s.queueJob(7401)
	insts := s.consumeOnce()
	s.exhaust(insts)
	insts = s.consumeAged(31 * time.Second)
	s.exhaust(insts)
	insts = s.consumeAged(61 * time.Second)
	s.Require().Len(insts, 3)
	s.exhaust(insts)
	s.Require().Len(s.consumeAged(5*time.Second), 3, "120s delay not reached")
	for _, in := range insts { // runnerCleanup
		s.Require().NoError(s.store.DeleteInstance(s.adminCtx, s.pool.ID, in.Name))
	}
	maxRunners := uint(5000)
	pool, err := s.store.UpdateEntityPool(s.adminCtx, s.entity, s.pool.ID, params.UpdatePoolParams{MaxRunners: &maxRunners})
	s.Require().NoError(err)
	s.pool = pool
	cache.SetEntityPool(s.entity.ID, pool)
	for i := 0; i < maxTalliedJobs; i++ {
		_, err := s.store.CreateInstance(s.adminCtx, s.pool.ID, params.CreateInstanceParams{
			Name:            fmt.Sprintf("dead-%d", i),
			OSType:          commonParams.Linux,
			OSArch:          commonParams.Amd64,
			Status:          commonParams.InstanceError,
			CreateAttempt:   maxCreateAttempts,
			AditionalLabels: []string{fmt.Sprintf("%s=%d", jobLabelPrefix, 900000+i)},
		})
		s.Require().NoError(err)
	}
	created, err := s.store.ListPoolInstances(s.adminCtx, s.pool.ID, false)
	s.Require().NoError(err)
	s.exhaust(created) // CreateInstance does not persist CreateAttempt
	s.consumeAged(5 * time.Second)
	all, err := s.store.ListPoolInstances(s.adminCtx, s.pool.ID, false)
	s.Require().NoError(err)
	n := 0
	for _, in := range all {
		if jobIDFromLabels(in.AditionalLabels) == 7401 {
			n++
		}
	}
	s.Equal(0, n, "back-off of the stuck job must hold 5s after its last lock")
}

// fullPass is one consumeQueuedJobs pass with every job aged `age`, plus fake
// queued jobs locked by another manager (they keep their tally entries alive).
func (s *PoolStressTestSuite) fullPass(age time.Duration, fakes []int64) []params.Instance {
	s.syncJobsFromDB()
	other := uuid.New()
	s.mgr.mux.Lock()
	for id, j := range s.mgr.jobs {
		j.UpdatedAt = time.Now().Add(-age)
		s.mgr.jobs[id] = j
	}
	for _, id := range fakes {
		s.mgr.jobs[id] = params.Job{WorkflowJobID: id, Status: "queued", LockedBy: other, UpdatedAt: time.Now()}
	}
	s.mgr.mux.Unlock()
	s.Require().NoError(s.mgr.consumeQueuedJobs())
	instances, err := s.store.ListPoolInstances(s.adminCtx, s.pool.ID, false)
	s.Require().NoError(err)
	return instances
}

func (s *PoolStressTestSuite) victimRunners(insts []params.Instance, victim int64) int {
	n := 0
	for _, in := range insts {
		if jobIDFromLabels(in.AditionalLabels) == victim {
			n++
		}
	}
	return n
}

// TestFullTallyNeverLowersCountBelowRows: whatever the tally holds (full, or
// the entry lost), a job whose dead row is still present keeps its delay. The
// victim has one dead row locked 5s ago (30s delay) while the tally is full
// of other queued jobs and another job's runner dies in the same pass.
func (s *PoolStressTestSuite) TestFullTallyNeverLowersCountBelowRows() {
	s.setupProviderMocks()
	const victim, other = int64(7601), int64(7602)
	s.queueJob(victim)
	first := s.consumeOnce()
	s.Require().Len(first, 1)
	s.exhaust(first)
	s.Require().Len(s.consumeAged(5*time.Second), 1, "victim tallied, 30s delay holds")
	var fakes []int64
	for i := int64(0); i < maxTalliedJobs-1; i++ {
		fakes = append(fakes, 500000+i)
		s.mgr.deadRunners.record(500000+i, "reaped-runner")
	}
	s.queueJob(other)
	second := s.fullPass(5*time.Second, fakes)
	s.Require().Len(second, 2, "other job gets its runner, victim still delayed")
	s.exhaust(second)
	third := s.fullPass(5*time.Second, fakes)
	s.Equal(1, s.victimRunners(third, victim), "victim must not get a second runner within 30s")

	// The same with the entry lost outright: only the row remains.
	s.mgr.deadRunners.mux.Lock()
	delete(s.mgr.deadRunners.jobs, victim)
	s.mgr.deadRunners.mux.Unlock()
	jr, err := s.mgr.liveJobRunners(map[int64]struct{}{})
	s.Require().NoError(err)
	s.GreaterOrEqual(jr.exhausted[victim], 1, "count is at least the dead rows present")
}
