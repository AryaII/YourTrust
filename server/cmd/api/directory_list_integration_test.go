//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/bounty"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// The production adapter's bounty-hall reads against the real claims and users tables, inside a read-only
// transaction (no FOR SHARE there): unknown ids are left out, the domain filter only returns that domain.
func TestFR_BT_1_SQLDirectoryHall_Integration(t *testing.T) {
	h := newDirHarness(t, 4)
	poster := h.fundedUser(1000)
	health := testenv.NewClaim(t, h.pool, poster, false)
	finance := ids.NewULID()
	_, err := h.pool.Exec(context.Background(),
		`INSERT INTO claims (id, title, domain, creator_id, status) VALUES ($1, '金融测试说法', 'finance', $2, 'normal')`,
		finance, poster)
	require.NoError(t, err)
	var nick string
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT nickname FROM users WHERE id=$1`, poster).Scan(&nick))

	ctx := context.Background()
	require.NoError(t, db.InTx(ctx, h.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ, READ ONLY")
		require.NoError(t, err)
		d := sqlDirectory{}
		refs, err := d.ClaimRefs(ctx, tx, []string{health.ID, finance, ids.NewULID()})
		require.NoError(t, err)
		assert.Equal(t, map[string]bounty.ClaimInfo{
			health.ID: {ID: health.ID, Title: health.Title, Domain: "health"},
			finance:   {ID: finance, Title: "金融测试说法", Domain: "finance"},
		}, refs)
		empty, err := d.ClaimRefs(ctx, tx, nil)
		require.NoError(t, err)
		assert.Empty(t, empty)

		nicks, err := d.Nicknames(ctx, tx, []string{poster, ids.NewULID()})
		require.NoError(t, err)
		assert.Equal(t, map[string]string{poster: nick}, nicks)

		fin, err := d.DomainClaimIDs(ctx, tx, "finance")
		require.NoError(t, err)
		assert.Contains(t, fin, finance)
		assert.NotContains(t, fin, health.ID)
		return nil
	}))

	// through the API: the newest finance bounty is this one, with the real title and nickname
	w := h.publish(poster, finance)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var d oapi.BountyDetail
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &d))

	req := httptest.NewRequest(http.MethodGet, "/api/v1/bounties?domain=finance", nil)
	rec := httptest.NewRecorder()
	h.e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var p oapi.BountyPage
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
	require.NotEmpty(t, p.Items)
	assert.Equal(t, d.Bounty.Id, p.Items[0].Id)
	assert.Equal(t, oapi.ClaimRef{Id: finance, Title: "金融测试说法", Domain: oapi.DomainFinance}, p.Items[0].Claim)
	assert.Equal(t, nick, p.Items[0].Poster.Nickname)
	for _, it := range p.Items {
		assert.Equal(t, oapi.DomainFinance, it.Claim.Domain)
	}
}
