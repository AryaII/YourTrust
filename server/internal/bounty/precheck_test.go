package bounty

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/AryaII/yourtrust/server/internal/bounty/bountydb"
)

// CI-A-013 (2): seq counts per taker, so after a reopen (B8) an old taker's submission may have the same seq as the
// new taker's current round. Only the current taker's latest submission may be decided by a result or the timeout.
func TestFR_BT_5_StaleOtherTaker(t *testing.T) {
	oldTaker, newTaker := "01OLDTAKER0000000000000000", "01NEWTAKER0000000000000000"
	task := "01TASK0000000000000000000A"
	b := bountydb.Bounty{ID: "b", Status: string(StatusAIPrecheck), TakerID: &newTaker, SubmissionCount: 1}
	cur := bountydb.BountySubmission{ID: "s2", BountyID: "b", TakerID: newTaker, Seq: 1, PrecheckStatus: precheckPending}
	old := bountydb.BountySubmission{ID: "s1", BountyID: "b", TakerID: oldTaker, Seq: 1, PrecheckStatus: precheckPending}

	assert.True(t, isCurrentSubmission(b, cur))
	assert.True(t, precheckOpen(b, cur, task))
	assert.False(t, isCurrentSubmission(b, old), "same seq, other taker")
	assert.False(t, precheckOpen(b, old, task))

	other := "01TASK0000000000000000000B"
	recorded := cur
	recorded.PrecheckTaskID = &task
	assert.True(t, precheckOpen(b, recorded, task))
	assert.False(t, precheckOpen(b, recorded, other), "a result of another task than the recorded one")

	decided := cur
	decided.PrecheckStatus = precheckFail
	assert.False(t, precheckOpen(b, decided, task))

	noTaker := b
	noTaker.TakerID = nil
	assert.False(t, isCurrentSubmission(noTaker, cur))
	moved := b
	moved.Status = string(StatusPendingAcceptance)
	assert.False(t, isCurrentSubmission(moved, cur))
	later := b
	later.SubmissionCount = 2
	assert.False(t, isCurrentSubmission(later, cur), "an earlier round of the same taker")
}
