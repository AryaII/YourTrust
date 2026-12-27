package arbitration

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/arbitration/arbitrationdb"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// FR-AR-4: the statement is 10–2000 characters after trimming (StatementRequest), CRLF becomes LF, tabs and line
// breaks are kept, other control characters and anything that is not {"text": string} are 400 VALIDATION_FAILED.
func TestFR_AR_4_ParseStatement(t *testing.T) {
	got, err := ParseStatement([]byte(`{"text":"  我提交了原始出处，\r\n发起人的拒绝理由不成立\t。 "}`))
	require.NoError(t, err)
	assert.Equal(t, "我提交了原始出处，\n发起人的拒绝理由不成立\t。", got)

	ok2000, err := ParseStatement([]byte(`{"text":"` + strings.Repeat("证", 2000) + `"}`))
	require.NoError(t, err)
	assert.Len(t, []rune(ok2000), 2000)

	for _, body := range []string{
		``, `[]`, `{}`, `{"text":1}`, `{"text":"太短了"}`, `{"text":"          九个字九个字九个"}`,
		`{"text":"` + strings.Repeat("证", 2001) + `"}`, `{"text":"包含控制字符\u0007的陈述内容"}`,
	} {
		_, err := ParseStatement([]byte(body))
		var pe *yterr.Error
		require.ErrorAs(t, err, &pe, body)
		assert.Equal(t, 400, pe.Status, body)
	}
}

// FR-AR-4: statement is offered to a party of a kind=bounty case that has not stated, while the case awaits
// statements and before its deadline; never to an arbitrator, after the deadline, in another state or twice.
func TestFR_AR_4_StatementAction(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	due := now.Add(time.Hour)
	a := arbitrationdb.Arbitration{Kind: KindBounty, Status: StatusAwaitingStatements, DueAt: &due}
	assert.True(t, statementAction(a, oapi.ArbitrationViewMyRolePoster, false, now))
	assert.True(t, statementAction(a, oapi.ArbitrationViewMyRoleTaker, false, now))
	assert.False(t, statementAction(a, oapi.ArbitrationViewMyRoleArbitrator, false, now))
	assert.False(t, statementAction(a, oapi.ArbitrationViewMyRoleTaker, true, now), "already stated")
	assert.False(t, statementAction(a, oapi.ArbitrationViewMyRoleTaker, false, due), "at the deadline")

	m := a
	m.Status = StatusMediating
	assert.False(t, statementAction(m, oapi.ArbitrationViewMyRolePoster, false, now))
	r := a
	r.Kind = KindReview
	assert.True(t, statementAction(r, oapi.ArbitrationViewMyRoleDissenter, false, now), "R3a (FR-RV-8)")
	assert.False(t, statementAction(r, oapi.ArbitrationViewMyRoleDissenter, true, now), "R3a: once")
	assert.False(t, statementAction(r, oapi.ArbitrationViewMyRoleDissenter, false, due), "R3a: at the deadline")
	assert.False(t, statementAction(r, oapi.ArbitrationViewMyRolePoster, false, now), "kind review has no poster")
	assert.False(t, statementAction(r, oapi.ArbitrationViewMyRoleArbitrator, false, now))
}
