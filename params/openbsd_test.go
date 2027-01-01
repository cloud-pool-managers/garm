package params

import (
	"testing"

	"github.com/stretchr/testify/require"

	commonParams "github.com/cloudbase/garm-provider-common/params"
)

func TestOpenBSDForgeSupport(t *testing.T) {
	require.NoError(t, CheckForgeSupportsOS(GithubEndpointType, OpenBSD))
	require.NoError(t, CheckForgeSupportsOS(GiteaEndpointType, commonParams.Linux))
	require.NoError(t, CheckForgeSupportsOS(GiteaEndpointType, ""))
	require.ErrorContains(t, CheckForgeSupportsOS(GiteaEndpointType, OpenBSD), "not supported on Gitea")

	create := CreateTemplateParams{Name: "a-template", Data: []byte("data"), OSType: OpenBSD, ForgeType: GithubEndpointType}
	require.NoError(t, create.Validate())
	create.ForgeType = GiteaEndpointType
	require.ErrorContains(t, create.Validate(), "not supported on Gitea")
	create.ForgeType = GithubEndpointType
	create.OSType = "freebsd"
	require.ErrorContains(t, create.Validate(), "invalid OS type")
}
