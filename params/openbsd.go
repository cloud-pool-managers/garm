package params

import (
	runnerErrors "github.com/cloudbase/garm-provider-common/errors"
	commonParams "github.com/cloudbase/garm-provider-common/params"
)

// OpenBSD is the os_type of OpenBSD runners. garm-provider-common only defines
// linux and windows; nothing GARM calls there rejects another value, so the
// constant lives here instead of in a fork of the common library.
const OpenBSD commonParams.OSType = "openbsd"

// CheckForgeSupportsOS refuses the forge and OS combinations GARM cannot run.
// OpenBSD runners are built with github-act-runner, which speaks the GitHub
// Actions protocol only; Gitea publishes no OpenBSD runner GARM can install.
func CheckForgeSupportsOS(forge EndpointType, osType commonParams.OSType) error {
	if osType == OpenBSD && forge == GiteaEndpointType {
		return runnerErrors.NewBadRequestError("OpenBSD runners are not supported on Gitea: there is no runner GARM can install; use a GitHub entity")
	}
	return nil
}
