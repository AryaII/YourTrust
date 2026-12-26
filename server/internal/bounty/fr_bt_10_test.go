package bounty

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// actionOwner is the one role that may call each bounty action (PRD 13.4 状态与权限, FR-BT-10): the poster cancels,
// accepts and rejects; the taker submits, accepts the result and requests arbitration; take is for anyone else.
// rate belongs to both parties (M5, not offered yet), so it is left out here.
var actionOwner = map[oapi.BountyDetailAllowedActions]oapi.BountyDetailMyRole{
	oapi.BountyDetailAllowedActionsCancel:             oapi.BountyDetailMyRolePoster,
	oapi.BountyDetailAllowedActionsAccept:             oapi.BountyDetailMyRolePoster,
	oapi.BountyDetailAllowedActionsReject:             oapi.BountyDetailMyRolePoster,
	oapi.BountyDetailAllowedActionsSubmit:             oapi.BountyDetailMyRoleTaker,
	oapi.BountyDetailAllowedActionsAcceptResult:       oapi.BountyDetailMyRoleTaker,
	oapi.BountyDetailAllowedActionsRequestArbitration: oapi.BountyDetailMyRoleTaker,
	oapi.BountyDetailAllowedActionsTake:               oapi.BountyDetailMyRoleOther,
}

// FR-BT-10: the state table never offers a role the other side's action. For every stored state and every role,
// AllowedActions lists only actions that role owns; across all states each role gets exactly its own set.
func TestFR_BT_10_AllowedActionsOwnedByRole(t *testing.T) {
	type A = oapi.BountyDetailAllowedActions
	roles := []oapi.BountyDetailMyRole{oapi.BountyDetailMyRolePoster, oapi.BountyDetailMyRoleTaker, oapi.BountyDetailMyRoleOther}
	seen := map[oapi.BountyDetailMyRole]map[A]bool{}
	for _, role := range roles {
		seen[role] = map[A]bool{}
		for _, st := range AllStatuses {
			for _, a := range AllowedActions(st, role) {
				owner, ok := actionOwner[a]
				if assert.True(t, ok, "%s: action %s has no owner", st, a) {
					assert.Equal(t, owner, role, "%s: %s offered to %s", st, a, role)
				}
				seen[role][a] = true
			}
		}
	}
	assert.Equal(t, map[A]bool{oapi.BountyDetailAllowedActionsCancel: true, oapi.BountyDetailAllowedActionsAccept: true,
		oapi.BountyDetailAllowedActionsReject: true}, seen[oapi.BountyDetailMyRolePoster])
	assert.Equal(t, map[A]bool{oapi.BountyDetailAllowedActionsSubmit: true, oapi.BountyDetailAllowedActionsAcceptResult: true,
		oapi.BountyDetailAllowedActionsRequestArbitration: true}, seen[oapi.BountyDetailMyRoleTaker])
	assert.Equal(t, map[A]bool{oapi.BountyDetailAllowedActionsTake: true}, seen[oapi.BountyDetailMyRoleOther])
}
