package arbitration

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
)

// FR-AR-6: the reason of a recusal is 5–500 characters after trimming (RecuseRequest), CRLF becomes LF, tabs and line
// breaks are kept, other control characters and anything that is not {"reason": string} are 400 VALIDATION_FAILED.
func TestFR_AR_6_ParseRecuse(t *testing.T) {
	got, err := ParseRecuse([]byte(`{"reason":"  与接单人相识，\r\n需要回避\t。 "}`))
	require.NoError(t, err)
	assert.Equal(t, "与接单人相识，\n需要回避\t。", got)

	for _, n := range []int{5, 500} {
		r, err := ParseRecuse([]byte(`{"reason":"` + strings.Repeat("避", n) + `"}`))
		require.NoError(t, err, n)
		assert.Len(t, []rune(r), n)
	}
	for _, body := range []string{
		``, `[]`, `{}`, `{"reason":1}`, `{"reason":"四个字啊"}`, `{"reason":"    四个字啊    "}`,
		`{"reason":"` + strings.Repeat("避", 501) + `"}`, `{"reason":"包含控制\u0007字符"}`,
		`{"reason":"` + strings.Repeat("避", 499) + `   "}`, // maxLength 500 applies to the value as sent

	} {
		_, err := ParseRecuse([]byte(body))
		var pe *yterr.Error
		require.ErrorAs(t, err, &pe, body)
		assert.Equal(t, 400, pe.Status, body)
	}
}

// FR-AR-6: A8 applies while the case awaits statements, mediates or decides; never before the panel exists or once
// the case is closed.
func TestFR_AR_6_Recusable(t *testing.T) {
	for s, want := range map[string]bool{
		StatusAccepted: false, StatusAwaitingStatements: true, StatusMediating: true, StatusDeciding: true, StatusClosed: false,
	} {
		assert.Equal(t, want, recusable(s), s)
	}
}
