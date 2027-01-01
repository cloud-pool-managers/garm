package params

import (
	runnerErrors "github.com/cloudbase/garm-provider-common/errors"
	commonParams "github.com/cloudbase/garm-provider-common/params"
)

// OpenBSD is the os_type of OpenBSD runners. garm-provider-common only defines
// linux and windows; nothing GARM calls there rejects another value, so the
// constant lives here instead of in a fork of the common library.
const OpenBSD commonParams.OSType = "openbsd"

// CheckOSChange refuses a change to OpenBSD that keeps the previous template:
// that template installs a runner the guest cannot run.
func CheckOSChange(current, next commonParams.OSType, templateID *uint) error {
	if next == OpenBSD && current != OpenBSD && templateID == nil {
		return runnerErrors.NewBadRequestError("changing the os_type to openbsd requires a runner install template ID")
	}
	return nil
}

// CheckForgeSupportsOS refuses the forge and OS combinations GARM cannot run.
// OpenBSD runners are built with github-act-runner, which speaks the GitHub
// Actions protocol only; Gitea publishes no OpenBSD runner GARM can install.
func CheckForgeSupportsOS(forge EndpointType, osType commonParams.OSType) error {
	if osType == OpenBSD && forge == GiteaEndpointType {
		return runnerErrors.NewBadRequestError("OpenBSD runners are not supported on Gitea: there is no runner GARM can install; use a GitHub entity")
	}
	return nil
}
