package engine

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

func TestCuratedAgentToolSubset(t *testing.T) {
	registerTestToolset()
	owner := models.PredefinedID
	a := &models.Agent{TeamID: &owner, Owner: &owner, Toolsets: models.NewJSONB([]string{"testkit"}), Tools: models.NewJSONB([]string{"echo"})}
	st := runState{e: &Engine{}, scope: &tool.Scope{Agent: a}}
	got := st.bindTools(t.Context())
	require.Len(t, got, 1)
	assert.Equal(t, "echo", got[0].Name)
	a.Owner = new("user")
	assert.Len(t, st.bindTools(t.Context()), 1)
	a.Tools = models.JSONB[[]string]{}
	assert.Len(t, st.bindTools(t.Context()), 2)
}
