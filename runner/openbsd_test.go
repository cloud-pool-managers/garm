//go:build testing

package runner

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	runnerErrors "github.com/cloudbase/garm-provider-common/errors"
	commonParams "github.com/cloudbase/garm-provider-common/params"

	"github.com/cloudbase/garm/auth"
	"github.com/cloudbase/garm/cache"
	"github.com/cloudbase/garm/database"
	dbCommon "github.com/cloudbase/garm/database/common"
	garmTesting "github.com/cloudbase/garm/internal/testing"
	"github.com/cloudbase/garm/params"
)

type openBSDFixture struct {
	ctx    context.Context
	db     dbCommon.Store
	runner *Runner
}

func newOpenBSDFixture(t *testing.T) openBSDFixture {
	t.Helper()
	db, err := database.NewDatabase(context.Background(), garmTesting.GetTestSqliteDBConfig(t))
	require.NoError(t, err)
	ctx := garmTesting.ImpersonateAdminContext(context.Background(), db, t)
	return openBSDFixture{ctx: ctx, db: db, runner: &Runner{ctx: ctx, store: db}}
}

// poolOn creates a linux pool on a new organization of the given forge.
func (f openBSDFixture) poolOn(t *testing.T, forge params.EndpointType) (params.ForgeEntity, params.Pool) {
	t.Helper()
	var creds params.ForgeCredentials
	if forge == params.GiteaEndpointType {
		endpoint := garmTesting.CreateDefaultGiteaEndpoint(f.ctx, f.db, t)
		creds = garmTesting.CreateTestGiteaCredentials(f.ctx, "gitea-creds", f.db, t, endpoint)
	} else {
		endpoint := garmTesting.CreateDefaultGithubEndpoint(f.ctx, f.db, t)
		creds = garmTesting.CreateTestGithubCredentials(f.ctx, "github-creds", f.db, t, endpoint)
	}
	org, err := f.db.CreateOrganization(f.ctx, "org", creds, "secret", params.PoolBalancerTypeRoundRobin, false)
	require.NoError(t, err)
	entity, err := f.db.GetForgeEntity(f.ctx, params.ForgeEntityTypeOrganization, org.ID)
	require.NoError(t, err)
	pool, err := f.db.CreateEntityPool(f.ctx, entity, params.CreatePoolParams{
		ProviderName: "test-provider",
		MaxRunners:   4,
		Image:        "test",
		Flavor:       "test",
		OSType:       commonParams.Linux,
		OSArch:       commonParams.Amd64,
		Tags:         []string{"a-tag"},
	})
	require.NoError(t, err)
	return entity, pool
}

func requireBadRequest(t *testing.T, err error) {
	t.Helper()
	var badRequest *runnerErrors.BadRequestError
	require.ErrorAs(t, err, &badRequest)
	require.ErrorContains(t, err, "not supported on Gitea")
}

func TestOpenBSDIsRefusedOnGitea(t *testing.T) {
	f := newOpenBSDFixture(t)
	entity, pool := f.poolOn(t, params.GiteaEndpointType)
	update := params.UpdatePoolParams{OSType: params.OpenBSD}

	_, err := f.runner.findTemplate(f.ctx, entity, params.OpenBSD, nil)
	requireBadRequest(t, err)
	_, err = f.runner.UpdatePoolByID(f.ctx, pool.ID, update)
	requireBadRequest(t, err)
	_, err = f.runner.UpdateOrgPool(f.ctx, entity.ID, pool.ID, update)
	requireBadRequest(t, err)

	got, err := f.db.GetPoolByID(f.ctx, pool.ID)
	require.NoError(t, err)
	require.Equal(t, commonParams.Linux, got.OSType)
}

func TestOpenBSDIsAcceptedOnGithub(t *testing.T) {
	f := newOpenBSDFixture(t)
	entity, pool := f.poolOn(t, params.GithubEndpointType)

	template, err := f.runner.findTemplate(f.ctx, entity, params.OpenBSD, nil)
	require.NoError(t, err)
	require.Equal(t, "github_openbsd", template.Name)
	update := params.UpdatePoolParams{OSType: params.OpenBSD, TemplateID: &template.ID}

	got, err := f.runner.UpdatePoolByID(f.ctx, pool.ID, update)
	require.NoError(t, err)
	require.Equal(t, params.OpenBSD, got.OSType)
	got, err = f.runner.UpdateOrgPool(f.ctx, entity.ID, pool.ID, update)
	require.NoError(t, err)
	require.Equal(t, params.OpenBSD, got.OSType)
}

func TestOpenBSDIsRefusedOnGiteaRepositoryAndInstancePools(t *testing.T) {
	f := newOpenBSDFixture(t)
	endpoint := garmTesting.CreateDefaultGiteaEndpoint(f.ctx, f.db, t)
	creds := garmTesting.CreateTestGiteaCredentials(f.ctx, "gitea-creds", f.db, t, endpoint)
	repo, err := f.db.CreateRepository(f.ctx, "owner", "name", creds, "secret", params.PoolBalancerTypeRoundRobin, false)
	require.NoError(t, err)
	instance, err := f.db.CreateForgeInstance(f.ctx, endpoint.Name, creds, "secret", params.PoolBalancerTypeRoundRobin, false)
	require.NoError(t, err)

	for _, tc := range []struct {
		kind   params.ForgeEntityType
		id     string
		update func(context.Context, string, string, params.UpdatePoolParams) (params.Pool, error)
	}{
		{params.ForgeEntityTypeRepository, repo.ID, f.runner.UpdateRepoPool},
		{params.ForgeEntityTypeInstance, instance.ID, f.runner.UpdateForgeInstancePool},
	} {
		entity, err := f.db.GetForgeEntity(f.ctx, tc.kind, tc.id)
		require.NoError(t, err)
		pool, err := f.db.CreateEntityPool(f.ctx, entity, params.CreatePoolParams{
			ProviderName: "test-provider",
			MaxRunners:   1,
			Image:        "test",
			Flavor:       "test",
			OSType:       commonParams.Linux,
			OSArch:       commonParams.Amd64,
			Tags:         []string{"a-tag"},
		})
		require.NoError(t, err)
		_, err = tc.update(f.ctx, tc.id, pool.ID, params.UpdatePoolParams{OSType: params.OpenBSD})
		requireBadRequest(t, err)
	}
}

func TestOpenBSDRestoreTemplates(t *testing.T) {
	f := newOpenBSDFixture(t)
	osType := params.OpenBSD
	for _, param := range []params.RestoreTemplateRequest{
		{RestoreAll: true},
		{Forge: params.GithubEndpointType, OSType: params.OpenBSD},
	} {
		list, err := f.db.ListTemplates(f.ctx, &osType, nil, nil)
		require.NoError(t, err)
		require.Len(t, list, 1)
		require.NoError(t, f.db.DeleteTemplate(f.ctx, list[0].ID))

		require.NoError(t, f.runner.RestoreTemplate(f.ctx, param))
		list, err = f.db.ListTemplates(f.ctx, &osType, nil, nil)
		require.NoError(t, err)
		require.Len(t, list, 1)
		require.Equal(t, params.GithubEndpointType, list[0].ForgeType)
	}
}

// openBSDTemplateID is the ID of the seeded GitHub OpenBSD template.
func (f openBSDFixture) openBSDTemplateID(t *testing.T) *uint {
	t.Helper()
	osType := params.OpenBSD
	list, err := f.db.ListTemplates(f.ctx, &osType, nil, nil)
	require.NoError(t, err)
	require.Len(t, list, 1)
	return &list[0].ID
}

func TestOpenBSDChangeNeedsAnOpenBSDTemplate(t *testing.T) {
	f := newOpenBSDFixture(t)
	entity, pool := f.poolOn(t, params.GithubEndpointType)
	update := params.UpdatePoolParams{OSType: params.OpenBSD}

	for _, call := range []func() (params.Pool, error){
		func() (params.Pool, error) { return f.runner.UpdatePoolByID(f.ctx, pool.ID, update) },
		func() (params.Pool, error) { return f.runner.UpdateOrgPool(f.ctx, entity.ID, pool.ID, update) },
	} {
		_, err := call()
		require.ErrorContains(t, err, "requires a runner install template ID")
		var badRequest *runnerErrors.BadRequestError
		require.ErrorAs(t, err, &badRequest)
	}

	linux := commonParams.Linux
	list, err := f.db.ListTemplates(f.ctx, &linux, &entity.Credentials.ForgeType, nil)
	require.NoError(t, err)
	require.NotEmpty(t, list)
	_, err = f.runner.UpdatePoolByID(f.ctx, pool.ID, params.UpdatePoolParams{OSType: params.OpenBSD, TemplateID: &list[0].ID})
	require.ErrorContains(t, err, "failed to find suitable template")

	got, err := f.db.GetPoolByID(f.ctx, pool.ID)
	require.NoError(t, err)
	require.Equal(t, commonParams.Linux, got.OSType)

	// Once on OpenBSD, repeating the OS type needs no template.
	_, err = f.runner.UpdatePoolByID(f.ctx, pool.ID, params.UpdatePoolParams{OSType: params.OpenBSD, TemplateID: f.openBSDTemplateID(t)})
	require.NoError(t, err)
	_, err = f.runner.UpdatePoolByID(f.ctx, pool.ID, update)
	require.NoError(t, err)

	scaleSet, err := f.db.CreateEntityScaleSet(f.ctx, entity, params.CreateScaleSetParams{
		Name:         "a-scale-set",
		ProviderName: "test-provider",
		MaxRunners:   1,
		Image:        "test",
		Flavor:       "test",
		OSType:       commonParams.Linux,
		OSArch:       commonParams.Amd64,
	})
	require.NoError(t, err)
	_, err = f.runner.UpdateScaleSetByID(f.ctx, scaleSet.ID, params.UpdateScaleSetParams{OSType: params.OpenBSD})
	require.ErrorContains(t, err, "requires a runner install template ID")
}

func TestOpenBSDInstallScriptRefusesLineBreaks(t *testing.T) {
	f := newOpenBSDFixture(t)
	entity, pool := f.poolOn(t, params.GithubEndpointType)
	_, err := f.runner.UpdatePoolByID(f.ctx, pool.ID, params.UpdatePoolParams{OSType: params.OpenBSD, TemplateID: f.openBSDTemplateID(t)})
	require.NoError(t, err)
	instance, err := f.db.CreateInstance(f.ctx, pool.ID, params.CreateInstanceParams{
		Name:         "an-instance",
		OSType:       params.OpenBSD,
		OSArch:       commonParams.Amd64,
		Status:       commonParams.InstanceRunning,
		RunnerStatus: params.RunnerPending,
		CallbackURL:  "https://garm.example.com/callback",
		MetadataURL:  "https://garm.example.com/metadata",
	})
	require.NoError(t, err)

	fetch := func() ([]byte, error) {
		ctx := auth.SetInstanceParams(context.Background(), instance)
		ctx = auth.SetInstanceEntity(ctx, entity)
		return f.runner.GetRunnerInstallScript(auth.SetInstanceAuthToken(ctx, "a-token"))
	}
	script, err := fetch()
	require.NoError(t, err)
	require.Contains(t, string(script), "github-act-runner")

	instance.CallbackURL = "https://garm.example.com/callback\nGARM_EOF\nreboot"
	_, err = fetch()
	require.ErrorContains(t, err, "line break in a runner bootstrap value")
}

// There is no OpenBSD tool in GitHub's list: neither the install script nor the
// instance metadata may look for one.
func TestOpenBSDNeedsNoGithubTools(t *testing.T) {
	f := newOpenBSDFixture(t)
	entity, pool := f.poolOn(t, params.GithubEndpointType)
	_, err := f.runner.UpdatePoolByID(f.ctx, pool.ID, params.UpdatePoolParams{OSType: params.OpenBSD, TemplateID: f.openBSDTemplateID(t)})
	require.NoError(t, err)

	instance, err := f.db.CreateInstance(f.ctx, pool.ID, params.CreateInstanceParams{
		Name:         "an-instance",
		OSType:       params.OpenBSD,
		OSArch:       commonParams.Amd64,
		Status:       commonParams.InstanceRunning,
		RunnerStatus: params.RunnerPending,
		CallbackURL:  "https://garm.example.com/callback",
		MetadataURL:  "https://garm.example.com/metadata",
	})
	require.NoError(t, err)

	install, err := f.runner.getRunnerInstallTemplateContext(instance, entity, "a-token", nil)
	require.NoError(t, err)
	require.Empty(t, install.DownloadURL)
	require.Equal(t, "a-token", install.CallbackToken)

	metadata, err := f.runner.GetInstanceMetadata(auth.SetInstanceParams(context.Background(), instance))
	require.NoError(t, err)
	require.Empty(t, metadata.RunnerTools.GetDownloadURL())

	instance.OSType = commonParams.Linux
	_, err = f.runner.getRunnerInstallTemplateContext(instance, entity, "a-token", nil)
	require.ErrorContains(t, err, "failed to get tools")

	// Tools are known, but none for this OS.
	cache.SetGithubToolsCache(entity, []commonParams.RunnerApplicationDownload{})
	_, err = f.runner.getRunnerInstallTemplateContext(instance, entity, "a-token", nil)
	require.ErrorContains(t, err, "failed to find tools")
}

func TestOpenBSDHasNoAgentTool(t *testing.T) {
	f := newOpenBSDFixture(t)

	_, err := f.runner.CreateGARMTool(f.ctx, params.CreateGARMToolParams{
		Name:    "garm-agent",
		Version: "v1.0.0",
		OSType:  params.OpenBSD,
		OSArch:  commonParams.Amd64,
	}, strings.NewReader("tool"))
	require.ErrorContains(t, err, "there is no garm-agent build for os_type openbsd")

	err = f.runner.DeleteGarmTool(f.ctx, string(params.OpenBSD), string(commonParams.Amd64))
	require.ErrorContains(t, err, "there is no garm-agent build for os_type openbsd")
}

// brokenEntityStore cannot read forge entities.
type brokenEntityStore struct {
	dbCommon.Store
}

var errBrokenEntity = errors.New("broken entity")

func (brokenEntityStore) GetForgeEntity(context.Context, params.ForgeEntityType, string) (params.ForgeEntity, error) {
	return params.ForgeEntity{}, errBrokenEntity
}

func TestOpenBSDPoolUpdateReportsAnUnreadableEntity(t *testing.T) {
	f := newOpenBSDFixture(t)
	_, pool := f.poolOn(t, params.GithubEndpointType)
	broken := &Runner{ctx: f.ctx, store: brokenEntityStore{f.db}}

	_, err := broken.UpdatePoolByID(f.ctx, pool.ID, params.UpdatePoolParams{OSType: params.OpenBSD})
	require.ErrorIs(t, err, errBrokenEntity)

	got, err := f.db.GetPoolByID(f.ctx, pool.ID)
	require.NoError(t, err)
	require.Equal(t, commonParams.Linux, got.OSType)
}
