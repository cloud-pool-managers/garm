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

// After a restart the stored copy comes from ListEntityScaleSets, which omits
// extra_specs and does not load endpoint, instances, template/proxy names or
// status messages. The first event is the full GetScaleSetByID shape; with
// only the state changed it must still be a status-only update.
func TestStatusOnlyUpdateAgainstListShapedCopyKeepsBackoff(t *testing.T) {
	c, entry, listed := backoffController(t)
	listed.ExtraSpecs = nil
	entry.scaleSet = listed

	full := listed
	full.ExtraSpecs = []byte(`{"k":"v"}`)
	full.Endpoint = params.ForgeEndpoint{Name: "github.com"}
	full.Instances = []params.Instance{{Name: "i-1"}}
	full.TemplateName = "tpl"
	full.ProxyName = "px"
	full.Tags = []params.Tag{{Name: "t"}}
	full.StatusMessages = []params.StatusMessage{{Message: "m"}}
	full.DesiredRunnerCount = 3
	full.State = params.ScaleSetError
	full.ExtendedState = "boom"
	full.UpdatedAt = time.Now()
	require.NoError(t, c.handleScaleSetUpdateOperation(full))

	require.False(t, c.backoff.ShouldRetry(scaleSetBackoffKey(listed)), "backoff must survive")
	require.Nil(t, entry.worker)
}

// Every user-editable field clears the backoff and recreates the worker.
func TestEveryEditableFieldCountsAsAUserEdit(t *testing.T) {
	edits := map[string]func(*params.ScaleSet){
		"prefix":    func(s *params.ScaleSet) { s.Prefix = "x" },
		"name":      func(s *params.ScaleSet) { s.Name = "other" },
		"disable":   func(s *params.ScaleSet) { s.DisableUpdate = true },
		"enabled":   func(s *params.ScaleSet) { s.Enabled = true },
		"max":       func(s *params.ScaleSet) { s.MaxRunners = 9 },
		"minidle":   func(s *params.ScaleSet) { s.MinIdleRunners = 2 },
		"bootstrap": func(s *params.ScaleSet) { s.RunnerBootstrapTimeout = 5 },
		"image":     func(s *params.ScaleSet) { s.Image = "img" },
		"flavor":    func(s *params.ScaleSet) { s.Flavor = "f" },
		"ostype":    func(s *params.ScaleSet) { s.OSType = "windows" },
		"osarch":    func(s *params.ScaleSet) { s.OSArch = "arm64" },
		"shell":     func(s *params.ScaleSet) { s.EnableShell = true },
		"group":     func(s *params.ScaleSet) { s.GitHubRunnerGroup = "g" },
		"template":  func(s *params.ScaleSet) { s.TemplateID = 4 },
		"proxy":     func(s *params.ScaleSet) { s.ProxyID = 5 },
		"extra":     func(s *params.ScaleSet) { s.ExtraSpecs = []byte(`{"a":2}`) },
	}
	for name, edit := range edits {
		t.Run(name, func(t *testing.T) {
			c, entry, sSet := backoffController(t)
			if name == "extra" {
				// ExtraSpecs is only compared once the stored copy knows it.
				sSet.ExtraSpecs = []byte(`{"a":1}`)
				entry.scaleSet = sSet
			}
			updated := sSet
			edit(&updated)
			require.NoError(t, c.handleScaleSetUpdateOperation(updated))
			// The runner group is part of the backoff key, hence updated's key.
			require.True(t, c.backoff.ShouldRetry(scaleSetBackoffKey(updated)), "backoff must be cleared")
			require.NotNil(t, entry.worker, "worker must be recreated")
		})
	}
}
