package main

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/auth"
)

// TestNfrSec_AdminRoleSourceDenyAll: until the roles table exists (CI-A-035) the API reads admin roles from
// auth.NoAdminRoles, so every admin operation answers 403 to every admin token. The route walk with real roles is
// TestNfrSec_AdminRoutesNeedTheirRoles_Integration.
func TestNfrSec_AdminRoleSourceDenyAll(t *testing.T) {
	require.Equal(t, auth.NoAdminRoles{}, adminRoleSource)
}
