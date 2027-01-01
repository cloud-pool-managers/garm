//go:build testing

package sql

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	commonParams "github.com/cloudbase/garm-provider-common/params"

	"github.com/cloudbase/garm/database/watcher"
	garmTesting "github.com/cloudbase/garm/internal/testing"
	"github.com/cloudbase/garm/params"
)

func systemTemplates(t *testing.T, ctx context.Context, db *sqlDatabase) map[string]params.Template {
	t.Helper()
	list, err := db.ListTemplates(ctx, nil, nil, nil)
	require.NoError(t, err)
	ret := map[string]params.Template{}
	for _, tpl := range list {
		if tpl.Owner != "system" {
			continue
		}
		full, err := db.GetTemplate(ctx, tpl.ID)
		require.NoError(t, err)
		_, dup := ret[full.Name]
		require.False(t, dup, "system template %s exists twice", full.Name)
		ret[full.Name] = full
	}
	return ret
}

func TestSeedAddsOpenBSDTemplate(t *testing.T) {
	watcher.InitWatcher(context.Background())
	defer watcher.CloseWatcher()
	db := newTestDB(t).(*sqlDatabase)
	ctx := garmTesting.ImpersonateAdminContext(context.Background(), db, t)

	fresh := systemTemplates(t, ctx, db)
	require.Contains(t, fresh, "github_openbsd")
	require.Equal(t, params.OpenBSD, fresh["github_openbsd"].OSType)
	require.Equal(t, params.GithubEndpointType, fresh["github_openbsd"].ForgeType)
	require.NotEmpty(t, fresh["github_openbsd"].Data)

	osType := params.OpenBSD
	gitea := params.GiteaEndpointType
	none, err := db.ListTemplates(ctx, &osType, &gitea, nil)
	require.NoError(t, err)
	require.Empty(t, none, "gitea must have no openbsd template")

	require.NoError(t, db.seedDefaults(ctx))
	require.Equal(t, fresh, systemTemplates(t, ctx, db), "seeding twice must change nothing")
}

// Every step of adding the template reports its own failure.
func TestSeedReportsOpenBSDTemplateErrors(t *testing.T) {
	watcher.InitWatcher(context.Background())
	defer watcher.CloseWatcher()
	db := newTestDB(t).(*sqlDatabase)
	ctx := garmTesting.ImpersonateAdminContext(context.Background(), db, t)
	require.NoError(t, db.DeleteTemplate(ctx, systemTemplates(t, ctx, db)["github_openbsd"].ID))

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	require.ErrorContains(t, db.ensureOpenBSDTemplate(cancelled), "failed to count templates")

	boom := errors.New("boom")
	read := openBSDTemplateContent
	t.Cleanup(func() { openBSDTemplateContent = read })
	openBSDTemplateContent = func(commonParams.OSType, params.EndpointType) ([]byte, error) {
		return nil, boom
	}
	err := db.ensureOpenBSDTemplate(ctx)
	require.ErrorIs(t, err, boom)
	require.ErrorContains(t, err, "failed to get openbsd template for github")
	openBSDTemplateContent = read

	require.NoError(t, db.conn.Callback().Create().Before("gorm:create").Register("refuse_create", func(tx *gorm.DB) {
		_ = tx.AddError(boom)
	}))
	require.ErrorContains(t, db.ensureOpenBSDTemplate(ctx), "failed to create github openbsd template")
	require.ErrorContains(t, db.seedDefaults(ctx), "failed to create the default openbsd template")
}

// A database seeded before OpenBSD was supported gets the new template, and
// nothing it already holds is touched.
func TestSeedUpgradesExistingDatabase(t *testing.T) {
	watcher.InitWatcher(context.Background())
	defer watcher.CloseWatcher()
	db := newTestDB(t).(*sqlDatabase)
	ctx := garmTesting.ImpersonateAdminContext(context.Background(), db, t)

	before := systemTemplates(t, ctx, db)
	require.NoError(t, db.DeleteTemplate(ctx, before["github_openbsd"].ID))

	edited := []byte("#!/bin/sh\n# edited by the operator\n")
	_, err := db.UpdateTemplate(ctx, before["github_linux"].ID, params.UpdateTemplateParams{Data: edited})
	require.NoError(t, err)
	mine, err := db.CreateTemplate(ctx, params.CreateTemplateParams{
		Name:      "github_openbsd",
		OSType:    commonParams.Linux,
		ForgeType: params.GithubEndpointType,
		Data:      []byte("#!/bin/sh\n# mine\n"),
	})
	require.NoError(t, err)
	old := systemTemplates(t, ctx, db)
	require.NotContains(t, old, "github_openbsd")

	require.NoError(t, db.seedDefaults(ctx))

	after := systemTemplates(t, ctx, db)
	require.Contains(t, after, "github_openbsd")
	require.Equal(t, edited, after["github_linux"].Data)
	delete(after, "github_openbsd")
	require.Equal(t, old, after)
	got, err := db.GetTemplate(ctx, mine.ID)
	require.NoError(t, err)
	require.Equal(t, mine, got)
}
