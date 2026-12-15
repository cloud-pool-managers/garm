package pool

import "time"

// TestTallyAboveRemainingRowsKeepsLongerDelay: after a partial runnerCleanup
// (2 runners tallied, 1 dead row left) the delay stays that of 2 dead runners
// (60 s), not that of the single remaining row (30 s).
func (s *PoolStressTestSuite) TestTallyAboveRemainingRowsKeepsLongerDelay() {
	s.setupProviderMocks()
	s.queueJob(7801)
	s.exhaust(s.consumeOnce())
	insts := s.consumeAged(31 * time.Second)
	s.Require().Len(insts, 2)
	s.exhaust(insts)
	s.Require().NoError(s.store.DeleteInstance(s.adminCtx, s.pool.ID, insts[0].Name))
	left := s.consumeAged(35 * time.Second)
	s.Len(left, 1, "tally of 2 outweighs the 1 remaining row: delay is 60s, not 30s")
}

// TestRefusedJobKeepsRowFloorThenDrains is the end-to-end check of the row
// floor of the dead-runner tally. The tally is already full of other queued
// jobs when the victim's runner dies: the victim is refused a slot (a full
// table refuses, it does not evict) but must still back off, because the count
// is floored by the errored rows themselves (PR #7 behaviour). Then the other
// jobs leave the queue, the next pass prunes them and the victim is recorded.
func (s *PoolStressTestSuite) TestRefusedJobKeepsRowFloorThenDrains() {
	s.setupProviderMocks()
	const victim = int64(7701)
	var fakes []int64
	for i := int64(0); i < maxTalliedJobs; i++ {
		fakes = append(fakes, 600000+i)
		s.mgr.deadRunners.record(600000+i, "reaped-runner")
	}
	s.queueJob(victim)
	first := s.fullPass(time.Minute, fakes)
	s.Require().Equal(1, s.victimRunners(first, victim))
	s.exhaust(first)
	second := s.fullPass(5*time.Second, fakes)
	s.mgr.deadRunners.mux.Lock()
	_, has := s.mgr.deadRunners.jobs[victim]
	size := len(s.mgr.deadRunners.jobs)
	s.mgr.deadRunners.mux.Unlock()
	s.False(has, "victim refused: tally full")
	s.Equal(maxTalliedJobs, size)
	s.Equal(1, s.victimRunners(second, victim), "refused victim must keep the row floor (back-off)")

	// The other jobs leave the queue: a pass without them (nil fakes; each pass
	// rebuilds the queue from the database) prunes their tally entries and the
	// victim is recorded. It keeps its delay after the drain.
	third := s.fullPass(5*time.Second, nil)
	s.Equal(1, s.victimRunners(third, victim), "recorded victim keeps its delay after the drain")
	s.mgr.deadRunners.mux.Lock()
	_, has = s.mgr.deadRunners.jobs[victim]
	size = len(s.mgr.deadRunners.jobs)
	s.mgr.deadRunners.mux.Unlock()
	s.True(has, "tally drained: victim now recorded")
	s.Equal(1, size)
}

// TestRefusedJobFallsBackToBaseBehaviourAfterReap pins the documented fallback
// of a job refused by a full tally once its dead row is reaped
// (job_unlock.go:159-162: "a refused job simply gets no remembered back-off, as
// on PR #7"). With the tally full the job is not remembered; after
// runnerCleanup deletes its dead row it is re-provisioned on the next pass,
// exactly as under PR #7 (no count, so no delay), with a single runner per
// pass, and that runner is a live one: later passes add nothing.
//
// The test pins the behaviour in both directions: a stricter policy (the job
// waiting after the reap) or a looser one (several runners per pass, or the
// live runner ignored) fails it. If the fallback is ever bounded on purpose,
// update this test with the change.
func (s *PoolStressTestSuite) TestRefusedJobFallsBackToBaseBehaviourAfterReap() {
	s.setupProviderMocks()
	const victim = int64(7901)
	var fakes []int64
	for i := int64(0); i < maxTalliedJobs; i++ {
		fakes = append(fakes, 600000+i)
		s.mgr.deadRunners.record(600000+i, "reaped-runner")
	}
	s.queueJob(victim)
	first := s.fullPass(time.Minute, fakes)
	s.Require().Equal(1, s.victimRunners(first, victim))
	s.exhaust(first)
	second := s.fullPass(5*time.Second, fakes)
	s.Require().Equal(1, s.victimRunners(second, victim), "dead row still present: row floor")

	// runnerCleanup reaps the dead row.
	for _, in := range second {
		if jobIDFromLabels(in.AditionalLabels) == victim {
			s.Require().NoError(s.store.DeleteInstance(s.adminCtx, s.pool.ID, in.Name))
		}
	}

	// Same as PR #7: re-provisioned on the next pass, even 5 s after its lock,
	// with exactly one runner (no storm within the pass)...
	third := s.fullPass(5*time.Second, fakes)
	s.Equal(1, s.victimRunners(third, victim), "refused job is re-provisioned once, at the base delay")
	// ...and that runner is live: further passes add no runner.
	for i := 0; i < 3; i++ {
		again := s.fullPass(5*time.Second, fakes)
		s.Equal(1, s.victimRunners(again, victim), "no further runner while the new one is live")
	}
	// The job is still not remembered: the table stays full of the others.
	s.mgr.deadRunners.mux.Lock()
	_, has := s.mgr.deadRunners.jobs[victim]
	size := len(s.mgr.deadRunners.jobs)
	s.mgr.deadRunners.mux.Unlock()
	s.False(has, "refused job stays out of the full tally")
	s.Equal(maxTalliedJobs, size)
}
