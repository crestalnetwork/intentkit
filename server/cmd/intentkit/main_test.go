package main

import (
	"github.com/stretchr/testify/require"
	"testing"
)

func TestAdminRejectsInvalidLimits(t *testing.T) {
	for _, args := range [][]string{nil, {"unknown", "id", "1"}, {"set-public-agent-limit", "id", "-1"}, {"set-public-agent-limit", "", "0"}, {"set-public-agent-limit", "id", "x"}} {
		require.Error(t, setLimit(t.Context(), nil, args))
	}
}
