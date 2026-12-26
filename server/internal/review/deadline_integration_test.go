//go:build integration

package review

import (
	"context"
	"math"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/platform/testenv"
)

// The voting deadline (CI-B-017 (4)): review_panels.due_at = opened + review.vote_hours; at the deadline every reviewer
// without a vote is recused and replaced by the C1 draw, with a new deadline; with too few eligible replacements
// nothing changes and the scan tries again. ReplaceLate is called on the test's own panel, so other tests' panels in
// the shared database are never touched; the scan test runs its clock 30 days in the past for the same reason.

// panelOf returns the open panel of claimID: id, due_at, version.
func (h *harness) panelOf(claimID string) (id string, due *time.Time, version int) {
	h.t.Helper()
	require.NoError(h.t, h.pool.QueryRow(context.Background(), `SELECT id, due_at, version FROM review_panels
		WHERE claim_id = $1 AND status = 'open'`, claimID).Scan(&id, &due, &version))
	return
}

// taskStatus returns reviewer id → status of every task of panelID (recused ones too).
func (h *harness) taskStatus(panelID string) map[string]string {
	h.t.Helper()
	rows, err := h.pool.Query(context.Background(), `SELECT reviewer_id, status FROM review_votes WHERE panel_id = $1`, panelID)
	require.NoError(h.t, err)
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) ([2]string, error) {
		var a [2]string
		return a, r.Scan(&a[0], &a[1])
	})
	require.NoError(h.t, err)
	m := map[string]string{}
	for _, a := range out {
		m[a[0]] = a[1]
	}
	return m
}

// claimEvents counts every outbox event of claimID (a replacement writes none).
func (h *harness) claimEvents(claimID string) int {
	return h.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id = $1`, claimID)
}

func (h *harness) replaceLate(panelID string) LateResult {
	h.t.Helper()
	res, err := h.svc.ReplaceLate(context.Background(), panelID)
	require.NoError(h.t, err)
	return res
}

// withParams returns a copy of the harness service that reads vals instead of config_params for those keys.
func (h *harness) withParams(vals map[string]int64) *Service {
	s := *h.svc
	s.Params = overrideParams{base: h.svc.Params, vals: vals}
	return &s
}

// TestFR_RV_1_VoteDeadline_SetWhenPanelOpens_Integration: C1 sets due_at = opened + review.vote_hours (72 h), and the
// reviewer's task in listAssignedReviews carries it.
func TestFR_RV_1_VoteDeadline_SetWhenPanelOpens_Integration(t *testing.T) {
	h := newHarness(t, 0)
	opened := h.clk.Now()
	c, tasks := h.openPanel()
	_, due, _ := h.panelOf(c)
	require.NotNil(t, due)
	assert.True(t, due.Equal(opened.Add(72*time.Hour)), "due_at %s, opened %s", due, opened)
	for r, task := range tasks {
		var found bool
		for _, it := range h.list(r, "open").Items {
			if it.Id == task {
				found = true
				require.NotNil(t, it.DueAt)
				assert.True(t, it.DueAt.Equal(*due))
			}
		}
		assert.True(t, found, "task of %s listed", r)
	}
}

// TestFR_RV_1_VoteDeadline_BeforeAndAfter_TwoLate_Integration: just before the deadline nothing changes; just after,
// the two reviewers who have not voted are recused at once and two eligible replacements (none of the panel, the
// creator or an evidence author) get tasks, the panel gets a new deadline of 72 h, and no event is written. A recused
// reviewer can no longer vote (409) and no longer sees the task; the replacements' votes close the panel.
func TestFR_RV_1_VoteDeadline_BeforeAndAfter_TwoLate_Integration(t *testing.T) {
	h := newHarness(t, 0)
	c, tasks := h.openPanel()
	panelID, due, version := h.panelOf(c)
	reviewers := keys(tasks)
	sortStrings(reviewers)
	voter, late := reviewers[0], reviewers[1:]
	require.Equal(t, http.StatusOK, h.vote(voter, tasks[voter], "supported", "").Code)
	events := h.claimEvents(c)

	h.clk.Set(due.Add(-time.Millisecond))
	res := h.replaceLate(panelID)
	assert.Equal(t, LateSkipNotDue, res.Skip)
	assert.Equal(t, map[string]string{voter: "voted", late[0]: "assigned", late[1]: "assigned"}, h.taskStatus(panelID))

	h.clk.Set(due.Add(time.Millisecond))
	res = h.replaceLate(panelID)
	require.Empty(t, res.Skip)
	assert.Equal(t, late, res.Recused)
	require.Len(t, res.Replacements, 2)
	require.NotNil(t, res.DueAt)
	assert.True(t, res.DueAt.Equal(h.clk.Now().Truncate(time.Microsecond).Add(72*time.Hour)))

	_, newDue, newVersion := h.panelOf(c)
	require.NotNil(t, newDue)
	assert.True(t, newDue.Equal(*res.DueAt), "stored deadline")
	assert.Equal(t, version+1, newVersion)
	st := h.taskStatus(panelID)
	require.Len(t, st, 5)
	assert.Equal(t, "voted", st[voter])
	for _, r := range late {
		assert.Equal(t, "recused", st[r])
	}
	creator := h.creatorOf(c)
	var authors []string
	rows, err := h.pool.Query(context.Background(), `SELECT author_id FROM evidences WHERE claim_id = $1`, c)
	require.NoError(t, err)
	authors, err = pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	for _, r := range res.Replacements {
		assert.Equal(t, "assigned", st[r])
		assert.NotContains(t, append(append([]string{creator, voter}, late...), authors...), r)
	}
	assert.Equal(t, events, h.claimEvents(c), "a replacement writes no event")
	vs, _, _ := h.state(c)
	assert.Equal(t, "in_review", vs)

	for _, r := range late {
		assert.Equal(t, http.StatusConflict, h.vote(r, tasks[r], "supported", "").Code, "recused reviewer votes")
		for _, it := range h.list(r, "open").Items {
			assert.NotEqual(t, tasks[r], it.Id, "recused task still listed")
		}
	}
	again := h.replaceLate(panelID)
	assert.Equal(t, LateSkipNotDue, again.Skip, "the new deadline holds")

	now := h.tasks(c) // recused rows included: 5
	require.Len(t, now, 5)
	for _, r := range res.Replacements {
		require.Equal(t, http.StatusOK, h.vote(r, now[r], "supported", "").Code)
	}
	vs, verdict, _ := h.state(c)
	assert.Equal(t, "provisional", vs)
	require.NotNil(t, verdict)
	assert.Equal(t, "supported", *verdict)
}

// TestFR_RV_1_VoteDeadline_NoCandidate_Integration: with no eligible replacement nothing is written: the late
// reviewer keeps the task and may still vote, the deadline stays, and the next attempt (now with candidates) replaces
// the one still late.
func TestFR_RV_1_VoteDeadline_NoCandidate_Integration(t *testing.T) {
	h := newHarness(t, 0)
	c, tasks := h.openPanel()
	panelID, due, version := h.panelOf(c)
	reviewers := keys(tasks)
	sortStrings(reviewers)
	h.clk.Set(due.Add(time.Hour))
	events := h.claimEvents(c)

	none := h.withParams(map[string]int64{KeyMinReputation: math.MaxInt32})
	res, err := none.ReplaceLate(context.Background(), panelID)
	require.NoError(t, err)
	assert.Equal(t, LateSkipFewReviewers, res.Skip)
	assert.Equal(t, 0, res.Candidates)
	assert.Equal(t, 3, res.Late)
	for _, r := range reviewers {
		assert.Equal(t, "assigned", h.taskStatus(panelID)[r])
	}
	_, sameDue, sameVersion := h.panelOf(c)
	assert.True(t, sameDue.Equal(*due))
	assert.Equal(t, version, sameVersion)
	assert.Equal(t, events, h.claimEvents(c))

	require.Equal(t, http.StatusOK, h.vote(reviewers[0], tasks[reviewers[0]], "refuted", "").Code, "late but not replaced: may vote")
	res = h.replaceLate(panelID)
	require.Empty(t, res.Skip)
	assert.Equal(t, reviewers[1:], res.Recused)
	assert.Len(t, res.Replacements, 2)
}

// TestFR_RV_1_VoteDeadline_TwoLateOneCandidate_Integration: two late reviewers and exactly one eligible candidate
// (a threshold no other user reaches): nothing is written (all or nothing, CI-B-019), so no panel is left with a
// recused seat and nobody to fill it; with a second candidate the next attempt replaces both.
func TestFR_RV_1_VoteDeadline_TwoLateOneCandidate_Integration(t *testing.T) {
	h := newHarness(t, 0)
	c, tasks := h.openPanel()
	panelID, due, version := h.panelOf(c)
	reviewers := keys(tasks)
	sortStrings(reviewers)
	require.Equal(t, http.StatusOK, h.vote(reviewers[0], tasks[reviewers[0]], "supported", "").Code)
	h.clk.Set(due.Add(time.Second))

	const threshold = math.MaxInt32 - 2
	first := h.reviewer("health", threshold)
	created := []string{first}
	t.Cleanup(func() { // keep the shared database free of users above the threshold
		_, _ = h.pool.Exec(context.Background(), `UPDATE users SET is_reviewer = false WHERE id = ANY($1::bpchar[])`, created)
	})
	high := h.withParams(map[string]int64{KeyMinReputation: threshold})
	res, err := high.ReplaceLate(context.Background(), panelID)
	require.NoError(t, err)
	assert.Equal(t, LateSkipFewReviewers, res.Skip)
	assert.Equal(t, 1, res.Candidates)
	assert.Equal(t, 2, res.Late)
	assert.Empty(t, res.Recused)
	st := h.taskStatus(panelID)
	assert.Equal(t, map[string]string{reviewers[0]: "voted", reviewers[1]: "assigned", reviewers[2]: "assigned"}, st)
	_, sameDue, sameVersion := h.panelOf(c)
	assert.True(t, sameDue.Equal(*due))
	assert.Equal(t, version, sameVersion)

	second := h.reviewer("health", threshold)
	created = append(created, second)
	res, err = high.ReplaceLate(context.Background(), panelID)
	require.NoError(t, err)
	require.Empty(t, res.Skip)
	assert.Equal(t, reviewers[1:], res.Recused)
	assert.ElementsMatch(t, []string{first, second}, res.Replacements)
}

// TestFR_RV_1_VoteDeadline_RecusedNeverOnLaterPanel_Integration: a reviewer recused at the deadline is excluded from
// the claim's later panels. Made deterministic: a threshold no other user reaches, the recused reviewer and two new
// users above it; the next C1 finds only the two (it would find three without the exclusion) and opens nothing.
func TestFR_RV_1_VoteDeadline_RecusedNeverOnLaterPanel_Integration(t *testing.T) {
	h := newHarness(t, 0)
	c, tasks := h.openPanel()
	panelID, due, _ := h.panelOf(c)
	reviewers := keys(tasks)
	sortStrings(reviewers)
	require.Equal(t, http.StatusOK, h.vote(reviewers[0], tasks[reviewers[0]], "supported", "").Code)
	require.Equal(t, http.StatusOK, h.vote(reviewers[1], tasks[reviewers[1]], "refuted", "").Code)
	gone := reviewers[2]
	h.clk.Set(due.Add(time.Second))
	res := h.replaceLate(panelID)
	require.Equal(t, []string{gone}, res.Recused)
	sub := res.Replacements[0]
	require.Equal(t, http.StatusOK, h.vote(sub, h.tasks(c)[sub], "insufficient", "").Code)
	h.requireNoVerdict(c, "no_verdict") // C3

	const threshold = math.MaxInt32 - 1
	h.exec(`UPDATE user_domain_reputation SET score = $2 WHERE user_id = $1 AND domain = 'health'`, gone, threshold)
	fresh := []string{h.reviewer("health", threshold), h.reviewer("health", threshold)}
	t.Cleanup(func() { // keep the shared database free of users above the threshold
		_, _ = h.pool.Exec(context.Background(), `UPDATE users SET is_reviewer = false WHERE id = ANY($1::bpchar[])`,
			append(fresh, gone))
	})
	tx, err := h.pool.Begin(context.Background())
	require.NoError(t, err)
	all, err := account.EligibleReviewers(context.Background(), tx, "health", threshold, nil)
	_ = tx.Rollback(context.Background())
	require.NoError(t, err)
	require.Contains(t, all, gone, "the recused reviewer is otherwise eligible")

	h.clk.Advance(time.Minute)
	h.evidence(c, testenv.NewUser(t, h.pool, "human"))
	high := h.withParams(map[string]int64{KeyMinReputation: threshold})
	open, err := high.Open(context.Background(), c)
	require.NoError(t, err)
	assert.Equal(t, SkipFewCandidates, open.Skip)
	assert.Equal(t, 2, open.Candidates, "only the two new users; the recused reviewer is excluded")
}

// TestFR_RV_1_VoteDeadline_VoteDuringScan_OneWins_Integration: a late reviewer's vote and the deadline scan on the
// same panel at the same instant (pool of 2): either the vote lands (200, the panel closes, nobody is recused) or the
// recusal does (the vote is 409 and a replacement holds the task), never both.
func TestFR_RV_1_VoteDeadline_VoteDuringScan_OneWins_Integration(t *testing.T) {
	h := newHarness(t, 2)
	for i := range 6 {
		c, tasks := h.openPanel()
		panelID, due, _ := h.panelOf(c)
		reviewers := keys(tasks)
		sortStrings(reviewers)
		require.Equal(t, http.StatusOK, h.vote(reviewers[0], tasks[reviewers[0]], "supported", "").Code)
		require.Equal(t, http.StatusOK, h.vote(reviewers[1], tasks[reviewers[1]], "supported", "").Code)
		late := reviewers[2]
		h.clk.Set(due.Add(time.Second))

		var wg sync.WaitGroup
		var code int
		var res LateResult
		var scanErr error
		start := make(chan struct{})
		wg.Add(2)
		go func() { defer wg.Done(); <-start; code = h.vote(late, tasks[late], "refuted", "").Code }()
		go func() { defer wg.Done(); <-start; res, scanErr = h.svc.ReplaceLate(context.Background(), panelID) }()
		close(start)
		wg.Wait()
		require.NoError(t, scanErr)

		st := h.taskStatus(panelID)
		switch code {
		case http.StatusOK:
			assert.Equal(t, LateSkipClosed, res.Skip, "round %d: the vote closed the panel first", i)
			assert.Equal(t, "voted", st[late])
			assert.Len(t, st, 3)
			vs, _, _ := h.state(c)
			assert.Equal(t, "provisional", vs)
		case http.StatusConflict:
			assert.Equal(t, []string{late}, res.Recused, "round %d", i)
			assert.Equal(t, "recused", st[late])
			assert.Len(t, st, 4)
			vs, _, _ := h.state(c)
			assert.Equal(t, "in_review", vs)
		default:
			t.Fatalf("round %d: vote answered %d", i, code)
		}
	}
}

// TestFR_RV_1_VoteDeadline_TwelveScannersPoolOfTwo_Integration: 12 concurrent ReplaceLate on one due panel with a pool
// of 2 connections (AGENTS.md §8): the 3 late reviewers are replaced exactly once; the others find the new deadline.
func TestFR_RV_1_VoteDeadline_TwelveScannersPoolOfTwo_Integration(t *testing.T) {
	h := newHarness(t, 2)
	c, _ := h.openPanel()
	panelID, due, version := h.panelOf(c)
	h.clk.Set(due.Add(time.Second))

	var wg sync.WaitGroup
	var mu sync.Mutex
	replaced, notDue := 0, 0
	errs := make(chan error, 12)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := h.svc.ReplaceLate(ctx, panelID)
			if err != nil {
				errs <- err
				return
			}
			mu.Lock()
			defer mu.Unlock()
			replaced += len(res.Replacements)
			if res.Skip == LateSkipNotDue {
				notDue++
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	assert.Equal(t, 3, replaced)
	assert.Equal(t, 11, notDue)
	st := h.taskStatus(panelID)
	n := map[string]int{}
	for _, s := range st {
		n[s]++
	}
	assert.Equal(t, map[string]int{"recused": 3, "assigned": 3}, n)
	_, _, v := h.panelOf(c)
	assert.Equal(t, version+1, v)
}

// TestFR_RV_1_VoteDeadline_Scan_Integration: the worker's scan finds a due panel (and one opened before migration
// 0011, due_at NULL, by created_at + vote_hours) and replaces its late reviewers; just before the deadline it leaves
// the panel alone. The clock runs 30 days in the past so panels of tests running at the same time are never due. The
// scan also replaces late reviewers on open panels that earlier runs left behind with older deadlines (finished
// tests' data); the assertions read only this test's two panels.
func TestFR_RV_1_VoteDeadline_Scan_Integration(t *testing.T) {
	h := newHarness(t, 0)
	h.clk.Set(time.Now().UTC().Add(-30 * 24 * time.Hour).Truncate(time.Millisecond))
	c1, _ := h.openPanel()
	p1, due, _ := h.panelOf(c1)
	c2, _ := h.openPanel()
	p2, _, _ := h.panelOf(c2)
	h.exec(`UPDATE review_panels SET due_at = NULL WHERE id = $1`, p2) // a panel opened before migration 0011

	scan := func() {
		t.Helper()
		cur := DeadlineCursor{}
		for range 10000 { // one full pass, a page of 50 at a time
			res, err := h.svc.ScanDeadlines(context.Background(), 50, cur)
			require.NoError(t, err)
			if res.Next == (DeadlineCursor{}) {
				return
			}
			cur = res.Next
		}
		t.Fatal("the scan never finished a pass")
	}

	h.clk.Set(due.Add(-time.Millisecond))
	scan()
	for _, p := range []string{p1, p2} {
		for _, s := range h.taskStatus(p) {
			assert.Equal(t, "assigned", s, "before the deadline")
		}
	}

	h.clk.Set(due.Add(time.Second))
	scan()
	for _, p := range []string{p1, p2} {
		n := map[string]int{}
		for _, s := range h.taskStatus(p) {
			n[s]++
		}
		assert.Equal(t, map[string]int{"recused": 3, "assigned": 3}, n, "panel %s", p)
	}
	_, d2, _ := h.panelOf(c2)
	require.NotNil(t, d2, "the legacy panel got a deadline")
	assert.True(t, d2.After(due.Add(71*time.Hour)))
}
