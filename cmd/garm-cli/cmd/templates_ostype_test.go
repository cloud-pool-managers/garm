// Copyright 2027 Cloudbase Solutions SRL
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

//go:build testing

// The file name must not end in _openbsd_test.go: that is a GOOS constraint.

package cmd

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	commonParams "github.com/cloudbase/garm-provider-common/params"
	apiClient "github.com/cloudbase/garm/client"
	"github.com/cloudbase/garm/params"
)

func TestTemplateCommandsCheckOSType(t *testing.T) {
	oldInit, oldForge, oldOS, oldPath := needsInit, templateForgeType, templateOSType, templatePath
	flags := templateRestoreCmd.Flags()
	t.Cleanup(func() {
		needsInit, templateForgeType, templateOSType, templatePath = oldInit, oldForge, oldOS, oldPath
		flags.Lookup("forge-type").Changed = false
		flags.Lookup("os-type").Changed = false
	})
	needsInit, templatePath = false, ""

	// A server that records what restore sends, so that a request which should
	// have been refused shows up as a failed assertion.
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		bodies = append(bodies, string(body))
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	oldCli := apiCli
	t.Cleanup(func() { apiCli = oldCli })
	apiCli = apiClient.NewHTTPClientWithConfig(nil, apiClient.DefaultTransportConfig().
		WithHost(strings.TrimPrefix(server.URL, "http://")).WithSchemes([]string{"http"}))

	// restore only reads the two values when their flags were given.
	require.NoError(t, flags.Set("forge-type", string(params.GithubEndpointType)))
	for _, osType := range []commonParams.OSType{"", "plan9", "OpenBSD"} {
		require.NoError(t, flags.Set("os-type", string(osType)))
		// Both refusals keep upstream's wording.
		assert.ErrorContains(t, templateRestoreCmd.RunE(templateRestoreCmd, nil), "supported: linux, windows", "%q", osType)
		templateOSType = string(osType)
		assert.ErrorContains(t, templateCreateCmd.RunE(templateCreateCmd, nil), "supported: github, gitea", "%q", osType)
	}

	require.Empty(t, bodies, "a refused OS type must not reach the server")

	// An accepted OS type is what restore sends.
	for _, osType := range []commonParams.OSType{commonParams.Linux, commonParams.Windows, params.OpenBSD} {
		bodies = nil
		require.NoError(t, flags.Set("os-type", string(osType)))
		require.NoError(t, templateRestoreCmd.RunE(templateRestoreCmd, nil), osType)
		require.Len(t, bodies, 1, osType)
		assert.Contains(t, bodies[0], `"os_type":"`+string(osType)+`"`)
	}

	// An accepted OS type gets create to its next check.
	for _, osType := range []commonParams.OSType{commonParams.Linux, commonParams.Windows, params.OpenBSD} {
		templateOSType = string(osType)
		assert.ErrorContains(t, templateCreateCmd.RunE(templateCreateCmd, nil), "missing template path", osType)
	}
}
