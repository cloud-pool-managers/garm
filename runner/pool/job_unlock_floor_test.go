package pool

import "time"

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

	// The other jobs leave the queue: the next pass prunes them and the victim
	// is recorded.
	s.mgr.mux.Lock()
	for _, id := range fakes {
		delete(s.mgr.jobs, id)
	}
	s.mgr.mux.Unlock()
	s.fullPass(5*time.Second, nil)
	s.mgr.deadRunners.mux.Lock()
	_, has = s.mgr.deadRunners.jobs[victim]
	size = len(s.mgr.deadRunners.jobs)
	s.mgr.deadRunners.mux.Unlock()
	s.True(has, "tally drained: victim now recorded")
	s.Equal(1, size)
}
