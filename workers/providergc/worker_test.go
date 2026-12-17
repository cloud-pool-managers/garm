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

package providergc

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	commonParams "github.com/cloudbase/garm-provider-common/params"
	"github.com/cloudbase/garm/config"
	"github.com/cloudbase/garm/params"
	"github.com/cloudbase/garm/runner/common"
)

type fakeLister struct {
	mu    sync.Mutex
	items []params.Instance
	err   error
	calls int
}

func (f *fakeLister) ListAllInstances(_ context.Context) ([]params.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.items, f.err
}

// fakeProvider implements common.Provider only through the embedded nil
// interface; it is never called except through GarbageCollect.
type fakeProvider struct {
	common.Provider
	mu      sync.Mutex
	reqs    []common.GarbageCollectRequest
	res     common.GarbageCollectResult
	err     error
	block   chan struct{}
	started chan struct{}
	panics  bool
}

func (f *fakeProvider) GarbageCollect(ctx context.Context, req common.GarbageCollectRequest) (common.GarbageCollectResult, error) {
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	f.mu.Unlock()
	if f.started != nil {
		select {
		case f.started <- struct{}{}:
		default:
		}
	}
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return common.GarbageCollectResult{}, ctx.Err()
		}
	}
	if f.panics {
		panic("boom")
	}
	return f.res, f.err
}

func (f *fakeProvider) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}

func (f *fakeProvider) last() common.GarbageCollectRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reqs[len(f.reqs)-1]
}

// plainProvider does not implement GarbageCollector.
type plainProvider struct{ common.Provider }

func cfgFor(name, interval string) config.Provider {
	return config.Provider{Name: name, GarbageCollectInterval: interval}
}

func inst(name, provider string, pool, scaleSet bool) params.Instance {
	i := params.Instance{Name: name, ProviderName: provider}
	if pool {
		i.PoolID = "pool-" + name
	}
	if scaleSet {
		i.ScaleSetID = 7
	}
	return i
}

func TestKnownInstancesAcrossEntitiesPoolsAndScaleSets(t *testing.T) {
	all := []params.Instance{
		inst("repo-pool-b", "os", true, false),
		inst("org-pool-a", "os", true, false),
		inst("ent-scaleset", "os", false, true),
		inst("other-provider", "lxd", true, false),
		inst("org-pool-a", "os", true, false), // duplicate
		{Name: "", ProviderName: "os"},
	}
	// Every provider's runners are listed: two [[provider]] entries on one
	// tenancy, or a renamed provider, must not reap each other's objects.
	require.Equal(t, []string{"ent-scaleset", "org-pool-a", "other-provider", "repo-pool-b"}, knownInstances(all))
}

// The list sent to a provider holds the runners of the others too.
func TestRequestCarriesEveryProvidersInstances(t *testing.T) {
	p := &fakeProvider{}
	l := &fakeLister{items: []params.Instance{inst("mine", "os", true, false), inst("theirs", "lxd", true, false)}}
	w := newTestWorker(t, l, map[string]common.Provider{"os": p}, []config.Provider{cfgFor("os", "1m")})
	require.True(t, w.runPass(w.targets[0]))
	require.Equal(t, []string{"mine", "theirs"}, p.last().KnownInstances)
}

// The snapshot time is taken BEFORE the instances are read, in UTC.
func TestSnapshotTimeIsTakenBeforeTheRead(t *testing.T) {
	p := &fakeProvider{}
	var order []string
	l := &orderLister{order: &order}
	w := newTestWorker(t, l, map[string]common.Provider{"os": p}, []config.Provider{cfgFor("os", "1m")})
	at := time.Date(2026, 12, 17, 10, 0, 0, 0, time.FixedZone("x", 3600))
	w.now = func() time.Time { order = append(order, "now"); return at }
	require.True(t, w.runPass(w.targets[0]))
	require.Equal(t, []string{"now", "list"}, order)
	require.True(t, p.last().SnapshotTime.Equal(at))
	require.Equal(t, time.UTC, p.last().SnapshotTime.Location())
}

type orderLister struct{ order *[]string }

func (o *orderLister) ListAllInstances(_ context.Context) ([]params.Instance, error) {
	*o.order = append(*o.order, "list")
	return nil, nil
}

// A failing provider is logged at warn once, then at debug until a pass
// succeeds again.
func TestProviderFailureWarnsOnceThenDebug(t *testing.T) {
	logs := captureLogs(t)
	p := &fakeProvider{err: errors.New("no such command")}
	w := newTestWorker(t, &fakeLister{}, map[string]common.Provider{"os": p}, []config.Provider{cfgFor("os", "1m")})
	require.True(t, w.runPass(w.targets[0]))
	require.True(t, w.runPass(w.targets[0]))
	out := logs.String()
	require.Equal(t, 1, strings.Count(out, "level=WARN msg=\"garbage collection failed\""))
	require.Equal(t, 1, strings.Count(out, "level=DEBUG msg=\"garbage collection failed\""))

	p.mu.Lock()
	p.err = nil
	p.mu.Unlock()
	require.True(t, w.runPass(w.targets[0]))
	p.mu.Lock()
	p.err = errors.New("again")
	p.mu.Unlock()
	require.True(t, w.runPass(w.targets[0]))
	require.Equal(t, 2, strings.Count(logs.String(), "level=WARN msg=\"garbage collection failed\""))
}

func TestKnownInstancesKeepsEveryStatus(t *testing.T) {
	var all []params.Instance
	for _, st := range []commonParams.InstanceStatus{"creating", "running", "error", "pending_delete", "deleting", "deleted", "pending_force_delete"} {
		i := inst("r-"+string(st), "os", true, false)
		i.Status = st
		all = append(all, i)
	}
	require.Len(t, knownInstances(all), len(all))
}

func newTestWorker(t *testing.T, l InstanceLister, provs map[string]common.Provider, cfgs []config.Provider) *Worker {
	t.Helper()
	w := NewWorker(context.Background(), l, provs, cfgs)
	t.Cleanup(w.Stop)
	return w
}

func TestOptOutIsNeverCalled(t *testing.T) {
	p := &fakeProvider{}
	l := &fakeLister{}
	w := newTestWorker(t, l, map[string]common.Provider{"os": p}, []config.Provider{cfgFor("os", ""), cfgFor("os", "0")})
	require.Empty(t, w.targets)
	w.Start()
	time.Sleep(50 * time.Millisecond)
	require.Equal(t, 0, p.count())
	require.Equal(t, 0, l.calls)
}

func TestOptedInProviderWithoutGarbageCollectIsIgnored(t *testing.T) {
	w := newTestWorker(t, &fakeLister{}, map[string]common.Provider{"os": &plainProvider{}}, []config.Provider{cfgFor("os", "1m")})
	require.Empty(t, w.targets)
}

func TestInvalidIntervalIsIgnoredAndLogged(t *testing.T) {
	logs := captureLogs(t)
	p := &fakeProvider{}
	w := newTestWorker(t, &fakeLister{}, map[string]common.Provider{"os": p, "ok": &fakeProvider{}},
		[]config.Provider{cfgFor("os", "1s"), cfgFor("ok", "1m")})
	require.Len(t, w.targets, 1)
	require.Equal(t, "ok", w.targets[0].name)
	require.Contains(t, logs.String(), "invalid garbage collection interval")
	require.Contains(t, logs.String(), "provider=os")
}

func TestScheduling(t *testing.T) {
	p := &fakeProvider{res: common.GarbageCollectResult{Reaped: []common.ReapedObject{{Kind: "volume", ID: "v1", Name: "x", Reason: "orphan"}}}}
	l := &fakeLister{items: []params.Instance{inst("a", "os", true, false), inst("b", "os", false, true)}}
	w := newTestWorker(t, l, map[string]common.Provider{"os": p, "idle": &fakeProvider{}}, []config.Provider{cfgFor("os", "1m"), cfgFor("idle", "")})
	require.Len(t, w.targets, 1)
	w.targets[0].interval = 10 * time.Millisecond
	w.Start()
	require.Eventually(t, func() bool { return p.count() >= 3 }, 5*time.Second, 5*time.Millisecond)
	require.Equal(t, []string{"a", "b"}, p.last().KnownInstances)
	w.Stop()
	n := p.count()
	time.Sleep(50 * time.Millisecond)
	require.Equal(t, n, p.count(), "no pass after Stop")
}

func TestDBErrorSkipsPass(t *testing.T) {
	p := &fakeProvider{}
	l := &fakeLister{err: errors.New("db down"), items: []params.Instance{inst("a", "os", true, false)}}
	w := newTestWorker(t, l, map[string]common.Provider{"os": p}, []config.Provider{cfgFor("os", "1m")})
	require.False(t, w.runPass(w.targets[0]))
	require.Equal(t, 0, p.count(), "provider must not be called when the instances cannot be read")
	require.Equal(t, 1, l.calls)
}

func TestProviderErrorDoesNotStopTheLoop(t *testing.T) {
	p := &fakeProvider{err: errors.New("cloud down")}
	w := newTestWorker(t, &fakeLister{}, map[string]common.Provider{"os": p}, []config.Provider{cfgFor("os", "1m")})
	w.targets[0].interval = 5 * time.Millisecond
	w.Start()
	require.Eventually(t, func() bool { return p.count() >= 3 }, 5*time.Second, 5*time.Millisecond)
}

// syncBuffer is a bytes.Buffer safe for slog from several goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func captureLogs(t *testing.T) *syncBuffer {
	t.Helper()
	buf := &syncBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

func TestProviderErrorIsLoggedAtWarnNotReportedAsDone(t *testing.T) {
	logs := captureLogs(t)
	p := &fakeProvider{err: errors.New("cloud down")}
	w := newTestWorker(t, &fakeLister{}, map[string]common.Provider{"os": p}, []config.Provider{cfgFor("os", "1m")})
	require.True(t, w.runPass(w.targets[0]))
	out := logs.String()
	require.Contains(t, out, "level=WARN")
	require.Contains(t, out, "garbage collection failed")
	require.Contains(t, out, "provider=os")
	require.NotContains(t, out, "pass done")
}

func TestReapedObjectsAreLoggedAtInfo(t *testing.T) {
	logs := captureLogs(t)
	p := &fakeProvider{res: common.GarbageCollectResult{
		Reaped: []common.ReapedObject{{Kind: "volume", ID: "v-1", Name: "n", Reason: "orphan"}},
	}}
	w := newTestWorker(t, &fakeLister{}, map[string]common.Provider{"os": p}, []config.Provider{cfgFor("os", "1m")})
	require.True(t, w.runPass(w.targets[0]))
	out := logs.String()
	require.Contains(t, out, "level=INFO")
	require.Contains(t, out, "garbage collected orphan object")
	require.Contains(t, out, "id=v-1")
	require.Contains(t, out, "pass done")
}

func TestProviderPanicIsContained(t *testing.T) {
	p := &fakeProvider{panics: true}
	w := newTestWorker(t, &fakeLister{}, map[string]common.Provider{"os": p}, []config.Provider{cfgFor("os", "1m")})
	require.NotPanics(t, func() { w.runPass(w.targets[0]) })
	require.False(t, w.targets[0].running.Load(), "guard released after a panic")
}

func TestEmptyKnownListIsAnEmptyArrayWhenNothingTracked(t *testing.T) {
	p := &fakeProvider{}
	w := newTestWorker(t, &fakeLister{}, map[string]common.Provider{"os": p}, []config.Provider{cfgFor("os", "1m")})
	require.True(t, w.runPass(w.targets[0]))
	require.NotNil(t, p.last().KnownInstances)
	require.Empty(t, p.last().KnownInstances)
}

func TestNoConcurrentPassesPerProvider(t *testing.T) {
	p := &fakeProvider{block: make(chan struct{}), started: make(chan struct{}, 1)}
	w := newTestWorker(t, &fakeLister{}, map[string]common.Provider{"os": p}, []config.Provider{cfgFor("os", "1m")})
	// A short pass timeout turns a missing guard into a wrong answer, not a hang.
	w.passTimeout = 2 * time.Second
	done := make(chan bool)
	go func() { done <- w.runPass(w.targets[0]) }()
	<-p.started
	require.False(t, w.runPass(w.targets[0]), "second pass while one runs must be refused")
	require.Equal(t, 1, p.count())
	close(p.block)
	require.True(t, <-done)
	require.True(t, w.runPass(w.targets[0]), "guard released after the pass")
}

func TestPassTimeoutBoundsTheProviderCall(t *testing.T) {
	p := &fakeProvider{block: make(chan struct{})}
	w := newTestWorker(t, &fakeLister{}, map[string]common.Provider{"os": p}, []config.Provider{cfgFor("os", "1m")})
	w.passTimeout = 20 * time.Millisecond
	start := time.Now()
	require.True(t, w.runPass(w.targets[0]))
	require.Less(t, time.Since(start), 5*time.Second)
}

func TestTwoProvidersAreIndependent(t *testing.T) {
	a, b := &fakeProvider{}, &fakeProvider{}
	l := &fakeLister{items: []params.Instance{inst("x", "a", true, false), inst("y", "b", true, false)}}
	w := newTestWorker(t, l, map[string]common.Provider{"a": a, "b": b}, []config.Provider{cfgFor("a", "1m"), cfgFor("b", "2m")})
	require.Len(t, w.targets, 2)
	for _, tg := range w.targets {
		w.runPass(tg)
	}
	require.Equal(t, []string{"x", "y"}, a.last().KnownInstances)
	require.Equal(t, []string{"x", "y"}, b.last().KnownInstances)
}
