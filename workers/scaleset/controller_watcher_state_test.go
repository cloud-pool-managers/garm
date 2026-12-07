// Copyright 2025 Cloudbase Solutions SRL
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
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/cloudbase/garm/database/common/mocks"
	"github.com/cloudbase/garm/params"
	"github.com/cloudbase/garm/runner/common"
	workersCommon "github.com/cloudbase/garm/workers/common"
)

// backoffController returns a controller holding one scale set without a
// running worker, whose backoff key has just recorded a failure (as the retry
// loop does when Start fails). A worker can be created for it.
func backoffController(t *testing.T) (*Controller, *scaleSet, params.ScaleSet) {
	t.Helper()
	store := mocks.NewStore(t)
	store.On("ControllerInfo", mock.Anything).Return(params.ControllerInfo{}, nil).Maybe()
	store.On("GetForgeEntity", mock.Anything, mock.Anything, mock.Anything).Return(params.ForgeEntity{}, nil).Maybe()

	sSet := params.ScaleSet{
		ID:           7,
		RepoID:       "repo-1",
		Name:         "ss",
		ProviderName: "prov",
		State:        params.ScaleSetPendingCreate,
	}
	c := &Controller{
		ctx:       context.Background(),
		store:     store,
		providers: map[string]common.Provider{"prov": nil},
		backoff: workersCommon.NewBackoff(workersCommon.BackoffConfig{
			Initial:    time.Hour,
			Multiplier: 1.5,
			Max:        time.Hour,
		}),
	}
	entry := &scaleSet{scaleSet: sSet}
	c.ScaleSets.Store(sSet.ID, entry)
	c.backoff.RecordFailure(scaleSetBackoffKey(sSet))
	require.False(t, c.backoff.ShouldRetry(scaleSetBackoffKey(sSet)))
	return c, entry, sSet
}

// The worker records its own registration failure on the scale set; the
// resulting update event must neither recreate the worker nor clear the
// backoff the retry loop just set.
func TestStatusOnlyUpdateKeepsBackoffAndWorker(t *testing.T) {
	c, entry, sSet := backoffController(t)

	updated := sSet
	updated.State = params.ScaleSetError
	updated.ExtendedState = "registration failed: request id 42"
	updated.UpdatedAt = time.Now()
	require.NoError(t, c.handleScaleSetUpdateOperation(updated))

	require.False(t, c.backoff.ShouldRetry(scaleSetBackoffKey(sSet)), "backoff must not be cleared")
	require.Nil(t, entry.worker, "worker must not be recreated")
	require.Equal(t, params.ScaleSetError, entry.scaleSet.State)
	require.Equal(t, updated.ExtendedState, entry.scaleSet.ExtendedState)

	// The reason changes on the next attempt (request id, IP): still a status update.
	updated.ExtendedState = "registration failed: request id 43"
	require.NoError(t, c.handleScaleSetUpdateOperation(updated))
	require.False(t, c.backoff.ShouldRetry(scaleSetBackoffKey(sSet)))
	require.Nil(t, entry.worker)
}

// A user edit (anything beyond the status fields) still recreates the worker
// and clears the backoff so the retry loop starts it at once.
func TestUserUpdateStillClearsBackoffAndRecreatesWorker(t *testing.T) {
	c, entry, sSet := backoffController(t)

	updated := sSet
	updated.Flavor = "bigger"
	require.NoError(t, c.handleScaleSetUpdateOperation(updated))

	require.True(t, c.backoff.ShouldRetry(scaleSetBackoffKey(sSet)), "backoff must be cleared")
	require.NotNil(t, entry.worker, "worker must be recreated")
	require.Equal(t, "bigger", entry.scaleSet.Flavor)
}
