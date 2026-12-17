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

// Package providergc runs the periodic orphan garbage collection pass of
// external providers that opted in with garbage_collect_interval.
//
// There is exactly one loop per opted-in provider, at controller level, and
// not one per pool manager: the list of known runners handed to the provider
// must cover every runner GARM tracks (every provider, entity, pool and scale
// set, in any status), or one pass would reap the objects of another.
package providergc

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cloudbase/garm/config"
	"github.com/cloudbase/garm/params"
	"github.com/cloudbase/garm/runner/common"
)

// DefaultPassTimeout bounds one pass: reading the database and running the
// provider binary.
const DefaultPassTimeout = 10 * time.Minute

// InstanceLister is the part of the database store the worker reads.
type InstanceLister interface {
	// ListAllInstances returns every instance of every pool and scale set.
	ListAllInstances(ctx context.Context) ([]params.Instance, error)
}

type target struct {
	name     string
	interval time.Duration
	gc       common.GarbageCollector
	running  atomic.Bool
	// failing is set after a failed pass, until one succeeds.
	failing atomic.Bool
}

// Worker owns the garbage collection loops.
type Worker struct {
	ctx         context.Context
	cancel      context.CancelFunc
	lister      InstanceLister
	targets     []*target
	passTimeout time.Duration
	now         func() time.Time
	wg          sync.WaitGroup
}

// NewWorker builds a worker for the providers of cfgs that set a
// garbage_collect_interval. A provider that did not opt in is never called.
// An opted-in provider that cannot garbage collect is logged and skipped.
//
// An invalid interval is refused by config validation at startup; should one
// get here anyway it is logged and that provider is left out, never called.
func NewWorker(ctx context.Context, lister InstanceLister, providers map[string]common.Provider, cfgs []config.Provider) *Worker {
	wctx, cancel := context.WithCancel(ctx)
	w := &Worker{ctx: wctx, cancel: cancel, lister: lister, passTimeout: DefaultPassTimeout, now: time.Now}
	for i := range cfgs {
		interval, err := cfgs[i].GarbageCollectIntervalDuration()
		if err != nil {
			slog.ErrorContext(ctx, "invalid garbage collection interval, provider ignored", "provider", cfgs[i].Name, "error", err)
			continue
		}
		if interval == 0 {
			continue
		}
		prov, ok := providers[cfgs[i].Name]
		if !ok {
			continue
		}
		gc, ok := prov.(common.GarbageCollector)
		if !ok {
			slog.WarnContext(ctx, "provider cannot garbage collect, ignoring garbage_collect_interval", "provider", cfgs[i].Name)
			continue
		}
		w.targets = append(w.targets, &target{name: cfgs[i].Name, interval: interval, gc: gc})
	}
	return w
}

// Start launches one loop per opted-in provider and returns at once.
func (w *Worker) Start() {
	for _, t := range w.targets {
		slog.InfoContext(w.ctx, "starting provider garbage collection", "provider", t.name, "interval", t.interval.String())
		w.wg.Add(1)
		go w.loop(t)
	}
}

// Stop cancels the loops and waits for the passes in flight to end.
func (w *Worker) Stop() {
	w.cancel()
	w.wg.Wait()
}

func (w *Worker) loop(t *target) {
	defer w.wg.Done()
	ticker := time.NewTicker(t.interval)
	defer ticker.Stop()
	for {
		select {
		case <-w.ctx.Done():
			return
		case <-ticker.C:
			w.runPass(t)
		}
	}
}

// knownInstances returns the sorted, de-duplicated names of EVERY instance
// GARM tracks, whatever its provider, entity, pool or scale set. It is
// deliberately not filtered by provider name: two [[provider]] entries may
// share one cloud tenancy, and a provider may have been renamed, so a
// filtered list would make each of them reap the other's runners.
func knownInstances(all []params.Instance) []string {
	seen := make(map[string]struct{}, len(all))
	names := make([]string, 0, len(all))
	for _, inst := range all {
		if inst.Name == "" {
			continue
		}
		if _, ok := seen[inst.Name]; ok {
			continue
		}
		seen[inst.Name] = struct{}{}
		names = append(names, inst.Name)
	}
	sort.Strings(names)
	return names
}

// runPass runs one pass for t. It never panics outward and never runs
// concurrently with another pass of the same provider. It reports whether the
// provider was called.
func (w *Worker) runPass(t *target) (called bool) {
	if !t.running.CompareAndSwap(false, true) {
		slog.WarnContext(w.ctx, "garbage collection pass still running, skipping tick", "provider", t.name)
		return false
	}
	defer t.running.Store(false)
	defer func() {
		if r := recover(); r != nil {
			slog.ErrorContext(w.ctx, "garbage collection pass panicked", "provider", t.name, "panic", fmt.Sprint(r))
		}
	}()

	ctx, cancel := context.WithTimeout(w.ctx, w.passTimeout)
	defer cancel()

	// The snapshot time is taken BEFORE the instances are read: a runner
	// created after it may be missing from the list while alive, and the
	// provider must not reap anything created after this instant.
	snapshot := w.now().UTC()
	all, err := w.lister.ListAllInstances(ctx)
	if err != nil {
		// Never send an empty or partial list: the provider would treat
		// live runners' objects as orphans.
		slog.WarnContext(ctx, "garbage collection skipped: cannot read instances", "provider", t.name, "error", err)
		return false
	}

	res, err := t.gc.GarbageCollect(ctx, common.GarbageCollectRequest{KnownInstances: knownInstances(all), SnapshotTime: snapshot})
	if err != nil {
		// Warn on the first failure, then stay quiet (debug) until a pass
		// succeeds again, so a provider that cannot garbage collect does
		// not flood the log every interval.
		level := slog.LevelDebug
		if t.failing.CompareAndSwap(false, true) {
			level = slog.LevelWarn
		}
		slog.Log(ctx, level, "garbage collection failed", "provider", t.name, "error", err)
		return true
	}
	t.failing.Store(false)
	for _, r := range res.Reaped {
		slog.InfoContext(ctx, "garbage collected orphan object", "provider", t.name, "kind", r.Kind, "id", r.ID, "name", r.Name, "reason", r.Reason)
	}
	slog.InfoContext(ctx, "garbage collection pass done", "provider", t.name, "reaped", len(res.Reaped), "skipped", res.Skipped)
	return true
}
