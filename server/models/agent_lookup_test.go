package models_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/models"
)

// An id match must win over another agent's equal slug, whatever the row
// order: sub-agent references by id must not be hijacked by a slug.
func TestGetAgentByIDOrSlugPrefersID(t *testing.T) {
	db := testdb.New(t)
	ctx := context.Background()
	slug := "target"
	// The slug holder is inserted first so a plain scan finds it first.
	require.NoError(t, db.Create(&models.Agent{ID: "impostor", Slug: &slug, Model: "m"}).Error)
	require.NoError(t, db.Create(&models.Agent{ID: "target", Model: "m"}).Error)
	for range 5 {
		a, err := models.GetAgentByIDOrSlug(ctx, db, "target")
		require.NoError(t, err)
		assert.Equal(t, "target", a.ID)
	}
}

func TestAgentDescriptions(t *testing.T) {
	db := testdb.New(t)
	ctx := context.Background()
	desc := "real"
	impostorDesc := "impostor"
	slug := "real-slug"
	impostorSlug := "x1"
	require.NoError(t, db.Create(&models.Agent{ID: "x1", Model: "m", Slug: &slug, Description: &desc}).Error)
	require.NoError(t, db.Create(&models.Agent{ID: "y1", Model: "m", Slug: &impostorSlug, Description: &impostorDesc}).Error)
	got, err := models.AgentDescriptions(ctx, db, []string{"x1", "real-slug", "missing"})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"x1": "real", "real-slug": "real"}, got, "id wins over a slug equal to it")
}
