// Copyright 2026 Cloudbase Solutions SRL
//
//	Licensed under the Apache License, Version 2.0 (the "License"); you may
//	not use this file except in compliance with the License. You may obtain
//	a copy of the License at
//
//	     http://www.apache.org/licenses/LICENSE-2.0
//
//	Unless required by applicable law or agreed to in writing, software
//	distributed under the License is distributed on an "AS IS" BASIS, WITHOUT
//	WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the
//	License for the specific language governing permissions and limitations
//	under the License.
package scaleset

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/mock"

	"github.com/cloudbase/garm/database/common/mocks"
	"github.com/cloudbase/garm/params"
)

func stateWorker(t *testing.T, state params.ScaleSetState, extended string) (*Worker, *mocks.Store) {
	t.Helper()
	store := mocks.NewStore(t)
	return &Worker{
		ctx:   context.Background(),
		store: store,
		scaleSet: params.ScaleSet{
			ID:            7,
			RepoID:        "repo-1",
			State:         state,
			ExtendedState: extended,
		},
	}, store
}

// expectUpdate asserts the exact state and reason the worker persists.
func expectUpdate(store *mocks.Store, state params.ScaleSetState, reason string) {
	store.On("UpdateEntityScaleSet", mock.Anything, mock.Anything, uint(7),
		mock.MatchedBy(func(p params.UpdateScaleSetParams) bool {
			return p.State != nil && *p.State == state &&
				p.ExtendedState != nil && *p.ExtendedState == reason
		}), mock.Anything).Return(params.ScaleSet{}, nil).Once()
}

func TestRegistrationSuccessMovesPendingCreateToCreated(t *testing.T) {
	w, store := stateWorker(t, params.ScaleSetPendingCreate, "")
	expectUpdate(store, params.ScaleSetCreated, "")

	if err := w.recordRegistration(nil); err != nil {
		t.Fatalf("recordRegistration(nil) = %v", err)
	}
	if w.scaleSet.State != params.ScaleSetCreated {
		t.Fatalf("state = %q, want %q", w.scaleSet.State, params.ScaleSetCreated)
	}
}

func TestRegistrationFailureRecordsErrorWithReason(t *testing.T) {
	w, store := stateWorker(t, params.ScaleSetPendingCreate, "")
	regErr := errors.New("error creating runner scale set: boom")
	expectUpdate(store, params.ScaleSetError, regErr.Error())

	if err := w.recordRegistration(regErr); !errors.Is(err, regErr) {
		t.Fatalf("recordRegistration returned %v, want the registration error", err)
	}
	if w.scaleSet.State != params.ScaleSetError || w.scaleSet.ExtendedState != regErr.Error() {
		t.Fatalf("worker state = %q/%q", w.scaleSet.State, w.scaleSet.ExtendedState)
	}
}

func TestRegistrationRecoveryClearsTheErrorReason(t *testing.T) {
	w, store := stateWorker(t, params.ScaleSetError, "boom")
	expectUpdate(store, params.ScaleSetCreated, "")

	if err := w.recordRegistration(nil); err != nil {
		t.Fatalf("recordRegistration(nil) = %v", err)
	}
	if w.scaleSet.State != params.ScaleSetCreated || w.scaleSet.ExtendedState != "" {
		t.Fatalf("worker state = %q/%q", w.scaleSet.State, w.scaleSet.ExtendedState)
	}
}

// No store expectation is set: mocks.NewStore fails the test on any call.
func TestRegistrationDoesNotWriteWhenNothingChanged(t *testing.T) {
	w, _ := stateWorker(t, params.ScaleSetCreated, "")
	if err := w.recordRegistration(nil); err != nil {
		t.Fatalf("recordRegistration(nil) = %v", err)
	}
}

func TestRegistrationDoesNotResurrectAScaleSetBeingDeleted(t *testing.T) {
	for _, state := range []params.ScaleSetState{params.ScaleSetPendingDelete, params.ScaleSetPendingForceDelete} {
		w, _ := stateWorker(t, state, "")
		if err := w.recordRegistration(nil); err != nil {
			t.Fatalf("%s: recordRegistration(nil) = %v", state, err)
		}
		if w.scaleSet.State != state {
			t.Fatalf("state = %q, want %q", w.scaleSet.State, state)
		}
	}
}

func TestRegistrationPersistFailureDoesNotMaskTheRegistrationError(t *testing.T) {
	w, store := stateWorker(t, params.ScaleSetPendingCreate, "")
	regErr := errors.New("github said no")
	store.On("UpdateEntityScaleSet", mock.Anything, mock.Anything, uint(7), mock.Anything, mock.Anything).
		Return(params.ScaleSet{}, errors.New("db down")).Once()

	if err := w.recordRegistration(regErr); !errors.Is(err, regErr) {
		t.Fatalf("recordRegistration returned %v, want the registration error", err)
	}
	if w.scaleSet.State != params.ScaleSetPendingCreate {
		t.Fatalf("state changed to %q although the write failed", w.scaleSet.State)
	}
}

// A scale set with no entity cannot be written to; the store must not be
// called (mocks.NewStore fails the test on an unexpected call).
func TestRegistrationWithoutEntityWritesNothing(t *testing.T) {
	w, _ := stateWorker(t, params.ScaleSetPendingCreate, "")
	w.scaleSet.RepoID = ""
	regErr := errors.New("boom")
	if err := w.recordRegistration(regErr); !errors.Is(err, regErr) {
		t.Fatalf("recordRegistration returned %v, want the registration error", err)
	}
	if w.scaleSet.State != params.ScaleSetPendingCreate {
		t.Fatalf("state = %q", w.scaleSet.State)
	}
}

// Start must record the failure and refuse to start the worker.
func TestStartRecordsRegistrationFailureAndFails(t *testing.T) {
	w, store := stateWorker(t, params.ScaleSetPendingCreate, "")
	store.On("ListScaleSetInstances", mock.Anything, uint(7), false).Return(nil, nil).Once()
	w.ensureFn = func() error { return errors.New("no runner group") }
	expectUpdate(store, params.ScaleSetError, "no runner group")

	err := w.Start()
	if err == nil || !strings.Contains(err.Error(), "failed to ensure scale set: no runner group") {
		t.Fatalf("Start() = %v, want the registration failure", err)
	}
	if w.running {
		t.Fatal("worker marked running after a failed registration")
	}
}
