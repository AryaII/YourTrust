//go:build integration

package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/lookup"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// TestNfrPerf_SeedLarge_Integration (CI-O-009 (3), CI-D-018): the large set is inserted by its own authors with a
// source the lookup finds (the same url_hash as lookup.NormalizeURL), likes and comments of voters only, in batches
// that each commit a whole range; a second run continues where the first stopped; a config smaller than the set is
// refused. All on a pool of one connection: nothing takes a second connection while a transaction is open.
// make perf-clean refuses while another row refers to the set (and deletes nothing of that batch), then deletes
// every row of the set and nothing else. CI-B-029 (1): each claim has evidence by other authors of the set; evidence
// the seed did not write, or a row referring to a seeded item, makes the clean refuse; a clean removes the rest.
func TestNfrPerf_SeedLarge_Integration(t *testing.T) {
	big := testenv.PG(t) // migrates; the test itself runs on a pool of one connection
	pcfg, err := pgxpool.ParseConfig(os.Getenv("YT_TEST_PG_DSN"))
	require.NoError(t, err)
	pcfg.MaxConns = 1
	ctx := context.Background()
	pool, err := pgxpool.NewWithConfig(ctx, pcfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	id := ids.NewULID()
	tag := "T" + strings.ToLower(id[len(id)-4:])
	cfg := perfSeedConfig{Users: 6, Authors: 2, Claims: 1, Host: "perf.yourtrust.test", SearchTerms: []string{"自来水", "地铁"},
		Large: perfLargeConfig{Claims: 4, Authors: 3, LikesPerClaim: 2, CommentsPerClaim: 2, EvidencePerClaim: 2, Batch: 3}}
	voterIDs, err := upsertPerfUsers(ctx, pool, 4, tag+"v")
	require.NoError(t, err)
	s := &perfSeeder{Pool: pool}
	now := time.Now().UTC().Truncate(time.Second)

	first, inserted, err := s.SeedLarge(ctx, cfg, voterIDs, tag, now)
	require.NoError(t, err)
	assert.Equal(t, 4, inserted)
	require.Len(t, first, 4)

	// a larger size continues from claim 4: batches 4..6 and 7
	cfg.Large.Claims = 8
	all, inserted, err := s.SeedLarge(ctx, cfg, voterIDs, tag, now)
	require.NoError(t, err)
	assert.Equal(t, 4, inserted, "only the missing claims are inserted")
	require.Len(t, all, 8)
	assert.Equal(t, first, all[:4], "the claims of the first run are kept, in order")
	authorIDs, err := existingPerfUsers(ctx, pool, tag+perfLargeTag)
	require.NoError(t, err)
	assert.Len(t, authorIDs, 3, "the set's own authors")
	isVoter := map[string]bool{}
	for _, v := range voterIDs {
		isVoter[v] = true
	}
	claimIDs := make([]string, len(all))
	for n, c := range all {
		claimIDs[n] = c.ID
		title, topic, url, domain, _ := perfLargeClaimSpec(cfg, n)
		assert.Equal(t, perfClaim{ID: c.ID, Title: title, Topic: topic, URL: url, Author: -1}, c)
		assert.Equal(t, n, perfLargeIndex(title))

		var gotTitle, gotDomain, creator string
		var votes, comments int
		require.NoError(t, pool.QueryRow(ctx, `SELECT title, domain::text, creator_id, vote_count, comment_count FROM claims WHERE id = $1`, c.ID).
			Scan(&gotTitle, &gotDomain, &creator, &votes, &comments))
		assert.Equal(t, title, gotTitle)
		assert.Equal(t, domain, gotDomain)
		assert.Contains(t, authorIDs, strings.TrimSpace(creator), "claim %d is created by a large author", n)
		assert.Equal(t, 2, votes)
		assert.Equal(t, 2, comments)

		norm, err := lookup.NormalizeURL(url, nil)
		require.NoError(t, err)
		var bound string
		require.NoError(t, pool.QueryRow(ctx, `SELECT claim_id FROM claim_sources WHERE url_hash = $1`, norm.URLHash).Scan(&bound))
		assert.Equal(t, c.ID, strings.TrimSpace(bound), "the lookup of claim %d's page finds it", n)

		rows, err := pool.Query(ctx, `SELECT user_id FROM votes WHERE claim_id = $1 AND kind = 'like' AND value = 'like'
			UNION ALL SELECT user_id FROM comments WHERE claim_id = $1`, c.ID)
		require.NoError(t, err)
		var actors int
		for rows.Next() {
			var u string
			require.NoError(t, rows.Scan(&u))
			assert.True(t, isVoter[strings.TrimSpace(u)], "likes and comments of claim %d come from voters", n)
			actors++
		}
		require.NoError(t, rows.Err())
		assert.Equal(t, 4, actors, "2 likes and 2 comments")

		// CI-B-029 (1): 2 evidence items of different authors of the set, neither the creator, with the mark
		var evidenceCount int
		require.NoError(t, pool.QueryRow(ctx, `SELECT evidence_count FROM claims WHERE id = $1`, c.ID).Scan(&evidenceCount))
		assert.Equal(t, 2, evidenceCount)
		rows, err = pool.Query(ctx, `SELECT author_id, body, status, has_material FROM evidences WHERE claim_id = $1`, c.ID)
		require.NoError(t, err)
		seen := map[string]bool{}
		for rows.Next() {
			var author, body, status string
			var material bool
			require.NoError(t, rows.Scan(&author, &body, &status, &material))
			author = strings.TrimSpace(author)
			assert.Contains(t, authorIDs, author, "evidence of claim %d is by an author of the set", n)
			assert.NotEqual(t, strings.TrimSpace(creator), author, "not by the claim's creator")
			assert.False(t, seen[author], "the items of claim %d have different authors", n)
			seen[author] = true
			assert.True(t, strings.HasPrefix(body, perfLargeEvidenceMark), body)
			assert.Equal(t, "active", status)
			assert.False(t, material)
		}
		require.NoError(t, rows.Err())
		assert.Len(t, seen, 2, "2 evidence items on claim %d", n)
	}

	cfg.Large.Claims = 5
	_, _, err = s.SeedLarge(ctx, cfg, voterIDs, tag, now)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "make perf-clean")

	// a favourite on one large claim, a ticket on a comment of another: with batches of 3 (three batches), the clean
	// refuses before the first one, names both tables, and deletes nothing at all
	fav := ids.NewULID()
	_, err = pool.Exec(ctx, `INSERT INTO favourites (id, user_id, target_type, target_id) VALUES ($1, $2, 'claim', $3)`, fav, voterIDs[0], claimIDs[7])
	require.NoError(t, err)
	var commentID string
	require.NoError(t, pool.QueryRow(ctx, `SELECT id FROM comments WHERE claim_id = $1 LIMIT 1`, claimIDs[2]).Scan(&commentID))
	ticket := ids.NewULID()
	_, err = pool.Exec(ctx, `INSERT INTO tickets (id, kind, target_type, target_id, due_at) VALUES ($1, 'report', 'comment', $2, now() + interval '1 day')`, ticket, commentID)
	require.NoError(t, err)
	n, err := s.CleanLarge(ctx, tag, 3)
	require.ErrorIs(t, err, errPerfLargeInUse)
	assert.Equal(t, 0, n)
	assert.Contains(t, err.Error(), "favourites")
	assert.Contains(t, err.Error(), "tickets", "a reference to a comment of the set counts")
	assert.Contains(t, err.Error(), "nothing was deleted")
	var left int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM claims WHERE id = ANY($1::bpchar[])`, claimIDs).Scan(&left))
	assert.Equal(t, 8, left, "not one batch deleted")
	_, err = pool.Exec(ctx, `DELETE FROM tickets WHERE id = $1`, ticket)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM favourites WHERE id = $1`, fav)
	require.NoError(t, err)

	// CI-B-029 (1): evidence the seed did not write stops the clean, even with the seed's mark in its body (a
	// voter's), and so does a row that refers to a seeded item (a ticket on it); nothing is deleted either time
	foreign := ids.NewULID()
	_, err = pool.Exec(ctx, `INSERT INTO evidences (id, claim_id, author_id, stance, body, source_url) VALUES ($1, $2, $3, 'support', $4, 'https://example.org/x')`,
		foreign, claimIDs[5], voterIDs[0], perfLargeEvidenceMark+"000005-9：仿冒")
	require.NoError(t, err)
	n, err = s.CleanLarge(ctx, tag, 3)
	require.ErrorIs(t, err, errPerfLargeInUse)
	assert.Equal(t, 0, n)
	assert.Contains(t, err.Error(), "evidences")
	_, err = pool.Exec(ctx, `DELETE FROM evidences WHERE id = $1`, foreign)
	require.NoError(t, err)
	var seededID string
	require.NoError(t, pool.QueryRow(ctx, `SELECT id FROM evidences WHERE claim_id = $1 LIMIT 1`, claimIDs[1]).Scan(&seededID))
	_, err = pool.Exec(ctx, `INSERT INTO tickets (id, kind, target_type, target_id, due_at) VALUES ($1, 'report', 'evidence', $2, now() + interval '1 day')`, ticket, seededID)
	require.NoError(t, err)
	n, err = s.CleanLarge(ctx, tag, 3)
	require.ErrorIs(t, err, errPerfLargeInUse)
	assert.Equal(t, 0, n)
	assert.Contains(t, err.Error(), "tickets", "a reference to a seeded evidence item counts")
	var evidenceLeft int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM evidences WHERE claim_id = ANY($1::bpchar[])`, claimIDs).Scan(&evidenceLeft))
	assert.Equal(t, 16, evidenceLeft, "no seeded evidence deleted while refusing")
	_, err = pool.Exec(ctx, `DELETE FROM tickets WHERE id = $1`, ticket)
	require.NoError(t, err)
	// an item by an author of the set but without the mark is not seeded either
	_, err = pool.Exec(ctx, `INSERT INTO evidences (id, claim_id, author_id, stance, body, source_url) VALUES ($1, $2, $3, 'refute', '手写的证据', 'https://example.org/y')`,
		foreign, claimIDs[6], authorIDs[0])
	require.NoError(t, err)
	n, err = s.CleanLarge(ctx, tag, 3)
	require.ErrorIs(t, err, errPerfLargeInUse)
	assert.Equal(t, 0, n)
	assert.Contains(t, err.Error(), "evidences", "an unmarked item of a set author")
	_, err = pool.Exec(ctx, `DELETE FROM evidences WHERE id = $1`, foreign)
	require.NoError(t, err)
	// a tip on a seeded item carries points: refused
	tip := ids.NewULID()
	_, err = pool.Exec(ctx, `INSERT INTO tips (id, evidence_id, from_user, amount, idem_key) VALUES ($1, $2, $3, 1, $4)`, tip, seededID, voterIDs[0], "perf-test-"+tip)
	require.NoError(t, err)
	n, err = s.CleanLarge(ctx, tag, 3)
	require.ErrorIs(t, err, errPerfLargeInUse)
	assert.Equal(t, 0, n)
	assert.Contains(t, err.Error(), "tips")
	_, err = pool.Exec(ctx, `DELETE FROM tips WHERE id = $1`, tip)
	require.NoError(t, err)

	// an account whose e-mail merely starts like the set's authors (a tester's), with a claim titled like a large
	// one: not an author of the set, so its claim stays
	lookalike := ids.NewULID()
	_, err = pool.Exec(ctx, `INSERT INTO users (id, nickname, email, kind) VALUES ($1, $2, $3, 'human')`,
		lookalike, "qa"+strings.ToLower(id[len(id)-6:]), "perf"+strings.ToLower(tag)+"large.u.qa@yourtrust.test")
	require.NoError(t, err)
	stranger := ids.NewULID()
	_, err = pool.Exec(ctx, `INSERT INTO claims (id, title, domain, creator_id) VALUES ($1, $2, 'other', $3)`, stranger, perfTitlePrefix+"L000000 号：测试", lookalike)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = big.Exec(context.Background(), `DELETE FROM claims WHERE id = $1`, stranger) })

	// another claim outside the set, with a like of a voter: untouched by the clean
	other := testenv.NewClaim(t, big, voterIDs[1], false)
	_, err = pool.Exec(ctx, `INSERT INTO votes (id, claim_id, user_id, kind, value) VALUES ($1, $2, $3, 'like', 'like')`, ids.NewULID(), other.ID, voterIDs[0])
	require.NoError(t, err)

	_, err = pool.Exec(ctx, `DELETE FROM favourites WHERE id = $1`, fav)
	require.NoError(t, err)
	deleted, err := s.CleanLarge(ctx, tag, 3)
	require.NoError(t, err)
	assert.Equal(t, 8, deleted, "three batches of at most 3")
	var claims, sources, votes, comments, evidence, otherVotes int
	require.NoError(t, pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM claims WHERE id = ANY($1::bpchar[])),
		(SELECT count(*) FROM claim_sources WHERE claim_id = ANY($1::bpchar[])),
		(SELECT count(*) FROM votes WHERE claim_id = ANY($1::bpchar[])),
		(SELECT count(*) FROM comments WHERE claim_id = ANY($1::bpchar[])),
		(SELECT count(*) FROM evidences WHERE claim_id = ANY($1::bpchar[])),
		(SELECT count(*) FROM votes WHERE claim_id = $2)`, claimIDs, other.ID).Scan(&claims, &sources, &votes, &comments, &evidence, &otherVotes))
	assert.Equal(t, [5]int{0, 0, 0, 0, 0}, [5]int{claims, sources, votes, comments, evidence}, "every row of the set is gone")
	assert.Equal(t, 1, otherVotes, "a claim outside the set keeps its rows")
	var strangerLeft int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM claims WHERE id = $1`, stranger).Scan(&strangerLeft))
	assert.Equal(t, 1, strangerLeft, "a look-alike account's claim is not the set's")
	deleted, err = s.CleanLarge(ctx, tag, 3)
	require.NoError(t, err)
	assert.Equal(t, 0, deleted, "a second clean has nothing to do")

	// after a clean the set can be seeded again from claim 0
	again, inserted, err := s.SeedLarge(ctx, cfg, voterIDs, tag, now)
	require.NoError(t, err)
	assert.Equal(t, 5, inserted)
	assert.Len(t, again, 5)
	_, err = s.CleanLarge(ctx, tag, 100)
	require.NoError(t, err)
}
