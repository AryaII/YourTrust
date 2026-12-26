//go:build integration

package bounty

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// filterHall builds a hall of seven bounties on this harness's claims (domain health), one minute apart:
//
//	b1 human open        reward 30  deadline +72h
//	b2 human cancelled   reward 50  deadline +24h
//	b3 human in_progress reward 30  deadline +48h
//	b4 ai    open        reward 20  deadline +24h (same deadline as b2)
//	b5 human open        reward 100 deadline +30h
//	b6 ai    open        reward 50  deadline +96h (same reward as b2)
//	b7 human in_progress reward 10  deadline +36h
//
// Rewards and deadlines have ties on purpose, so the second sort key decides.
func (h *harness) filterHall() []string {
	h.t.Helper()
	type spec struct {
		ai       bool
		reward   int64
		deadline time.Duration
		then     string // "", "cancel", "take"
	}
	specs := []spec{
		{false, 30, 72 * time.Hour, ""}, {false, 50, 24 * time.Hour, "cancel"}, {false, 30, 48 * time.Hour, "take"},
		{true, 20, 24 * time.Hour, ""}, {false, 100, 30 * time.Hour, ""}, {true, 50, 96 * time.Hour, ""},
		{false, 10, 36 * time.Hour, "take"},
	}
	t0 := h.clk.Now() // deadlines are absolute, so that two of them can be equal
	out := make([]string, 0, len(specs))
	for i, s := range specs {
		if i > 0 {
			h.clk.Advance(time.Minute)
		}
		poster := h.user()
		h.fund(poster, 3*s.reward+10)
		var id string
		if s.ai {
			id = h.publishedAI(poster, s.reward)
		} else {
			id = h.published(poster, s.reward)
		}
		_, err := h.pool.Exec(context.Background(), `UPDATE bounties SET deadline = $2 WHERE id = $1`, id, t0.Add(s.deadline))
		require.NoError(h.t, err)
		switch s.then {
		case "cancel":
			require.Equal(h.t, http.StatusOK, h.cancel(poster, newKey(), id).Code)
		case "take":
			h.takeOn(id)
		}
		out = append(out, id)
	}
	return out
}

// expectedOrder sorts items as the contract says for o (api/openapi.yaml listBounties, sort).
func expectedOrder(items []oapi.BountySummary, o string) []string {
	s := append([]oapi.BountySummary(nil), items...)
	newer := func(a, b oapi.BountySummary) bool {
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.After(b.CreatedAt)
		}
		return a.Id > b.Id
	}
	sort.SliceStable(s, func(i, j int) bool {
		a, b := s[i], s[j]
		switch o {
		case "reward_desc":
			if a.Reward != b.Reward {
				return a.Reward > b.Reward
			}
			return newer(a, b)
		case "deadline_asc":
			if !a.Deadline.Equal(b.Deadline) {
				return a.Deadline.Before(b.Deadline)
			}
			return a.Id < b.Id
		default:
			return newer(a, b)
		}
	})
	out := []string{}
	for _, it := range s {
		out = append(out, it.Id)
	}
	return out
}

// CI-C-011 (1): mode=human and mode=ai filter; total is that of the filtered list.
func TestFR_BT_1_ListBountiesMode_Integration(t *testing.T) {
	h := newHarness(t)
	b := h.filterHall()

	p, got := h.listIDs("", "&mode=human")
	assert.Equal(t, []string{b[6], b[4], b[2], b[1], b[0]}, got)
	assert.Equal(t, 5, *p.Total)
	for _, it := range p.Items {
		assert.Equal(t, oapi.BountySummaryModeHuman, it.Mode)
	}
	p, got = h.listIDs("", "&mode=ai")
	assert.Equal(t, []string{b[5], b[3]}, got)
	assert.Equal(t, 2, *p.Total)
	for _, it := range p.Items {
		assert.Equal(t, oapi.BountySummaryModeAi, it.Mode)
	}
	p, got = h.listIDs("", "&mode=ai&status=in_progress")
	assert.Empty(t, got)
	assert.NotNil(t, p.Items)
	assert.Equal(t, 0, *p.Total)
	p, got = h.listIDs(h.user(), "&mode=human&status=open")
	assert.Equal(t, []string{b[4], b[0]}, got)
	assert.Equal(t, 2, *p.Total)
}

// CI-C-011 (2): the three orders with their tie-breaks. reward_desc: b2 and b6 share 50, the newer (b6) first; b1 and
// b3 share 30, b3 first. deadline_asc: b2 and b4 share a deadline, the smaller id (b2) first.
func TestFR_BT_1_ListBountiesSort_Integration(t *testing.T) {
	h := newHarness(t)
	b := h.filterHall()

	_, got := h.listIDs("", "")
	assert.Equal(t, []string{b[6], b[5], b[4], b[3], b[2], b[1], b[0]}, got, "default is newest")
	_, got = h.listIDs("", "&sort=newest")
	assert.Equal(t, []string{b[6], b[5], b[4], b[3], b[2], b[1], b[0]}, got)
	_, got = h.listIDs("", "&sort=reward_desc")
	assert.Equal(t, []string{b[4], b[5], b[1], b[2], b[0], b[3], b[6]}, got)
	require.Less(t, b[1], b[3])
	_, got = h.listIDs("", "&sort=deadline_asc")
	assert.Equal(t, []string{b[1], b[3], b[4], b[6], b[2], b[0], b[5]}, got)

	// with status=open, the use the hall is meant for
	p, got := h.listIDs("", "&status=open&sort=deadline_asc")
	assert.Equal(t, []string{b[3], b[4], b[0], b[5]}, got)
	assert.Equal(t, 4, *p.Total)
	// the order key is reward, not created_at: the oldest open bounty (b1, 30) comes before the newer b4 (20)
	_, got = h.listIDs("", "&status=open&sort=reward_desc")
	assert.Equal(t, []string{b[4], b[5], b[0], b[3]}, got)
}

// inDomain lists with domain=<domain> (the harness Directory knows only this harness's claims, so the result is
// isolated from other tests).
func (h *harness) inDomain(domain, query string) (oapi.BountyPage, []string) {
	h.t.Helper()
	w := h.call(context.Background(), http.MethodGet, "/api/v1/bounties?domain="+domain+query, "", "", nil)
	require.Equal(h.t, http.StatusOK, w.Code, w.Body.String())
	p := decode[oapi.BountyPage](h.t, w)
	out := []string{}
	for _, it := range p.Items {
		out = append(out, it.Id)
	}
	return p, out
}

// Every combination of status, domain, mode and sort gives the filtered set of the full list in the contract's
// order, with the filtered total; paging with page_size=2 walks it without gaps or repeats. Two bounties (b2 human
// cancelled, b4 ai open) are moved to domain finance, so each domain holds both modes.
func TestFR_BT_1_ListBountiesFilterCombinations_Integration(t *testing.T) {
	h := newHarness(t)
	b := h.filterHall()
	for _, id := range []string{b[1], b[3]} {
		var claim string
		require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT claim_id FROM bounties WHERE id=$1`, id).Scan(&claim))
		h.dir.mu.Lock()
		c := h.dir.claims[claim]
		c.Domain = "finance"
		h.dir.claims[claim] = c
		h.dir.mu.Unlock()
	}
	health, _ := h.inDomain("health", "&page_size=50")
	finance, fin := h.inDomain("finance", "&page_size=50")
	require.Len(t, health.Items, 5)
	require.ElementsMatch(t, []string{b[1], b[3]}, fin)
	all := append(append([]oapi.BountySummary{}, health.Items...), finance.Items...)

	for _, domain := range []string{"health", "finance"} {
		for _, status := range []string{"", "open", "in_progress", "cancelled", "completed"} {
			for _, mode := range []string{"", "human", "ai"} {
				for _, o := range []string{"", "newest", "reward_desc", "deadline_asc"} {
					h.checkCombination(all, domain, status, mode, o)
				}
			}
		}
	}

	// a domain without claims: empty with every other filter
	w := h.call(context.Background(), http.MethodGet, "/api/v1/bounties?domain=education&mode=human&sort=reward_desc", "", "", nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, 0, *decode[oapi.BountyPage](t, w).Total)
}

// checkCombination compares one filtered list, its total and its pages with the expectation computed from all.
func (h *harness) checkCombination(all []oapi.BountySummary, domain, status, mode, o string) {
	t := h.t
	t.Helper()
	var want []oapi.BountySummary
	for _, it := range all {
		if string(it.Claim.Domain) == domain && (status == "" || string(it.Status) == status) &&
			(mode == "" || string(it.Mode) == mode) {
			want = append(want, it)
		}
	}
	q := ""
	if status != "" {
		q += "&status=" + status
	}
	if mode != "" {
		q += "&mode=" + mode
	}
	if o != "" {
		q += "&sort=" + o
	}
	name := fmt.Sprintf("domain=%q status=%q mode=%q sort=%q", domain, status, mode, o)
	p, got := h.inDomain(domain, q)
	assert.Equal(t, expectedOrder(want, o), got, name)
	assert.Equal(t, len(want), *p.Total, name)

	walked := []string{}
	for page := 1; page <= 4; page++ {
		pp, ids := h.inDomain(domain, fmt.Sprintf("%s&page=%d&page_size=2", q, page))
		assert.Equal(t, len(want), *pp.Total, name)
		assert.Equal(t, page*2 < len(want), pp.HasMore, name)
		walked = append(walked, ids...)
	}
	assert.Equal(t, expectedOrder(want, o), walked, name+" paged")
}

// mineIDs lists the caller's own bounties without the domain filter: the users are new, so nothing else matches.
func (h *harness) mineIDs(user, query string) (oapi.BountyPage, []string) {
	h.t.Helper()
	w := h.call(context.Background(), http.MethodGet, "/api/v1/bounties?"+query, user, "", nil)
	require.Equal(h.t, http.StatusOK, w.Code, w.Body.String())
	p := decode[oapi.BountyPage](h.t, w)
	out := []string{}
	for _, it := range p.Items {
		out = append(out, it.Id)
	}
	return p, out
}

// CI-O-004: mine=posted lists the caller's published bounties, mine=taken those it took; another user's bounties never
// appear; a user without bounties gets an empty page; mine combines with status, mode, sort and domain.
func TestFR_BT_1_ListBountiesMine_Integration(t *testing.T) {
	h := newHarness(t)
	alice, bob, carol := h.user(), h.user(), h.user()
	for _, u := range []string{alice, bob, carol} {
		h.fund(u, 1000)
		h.setRep(u, "health", 100)
	}
	a1 := h.published(alice, 10)
	h.clk.Advance(time.Minute)
	a2 := h.published(alice, 40) // bob takes it
	require.Equal(t, http.StatusOK, h.take(bob, newKey(), a2).Code)
	h.clk.Advance(time.Minute)
	a3 := h.publishedAI(alice, 20)
	h.clk.Advance(time.Minute)
	b1 := h.published(bob, 30) // alice takes it
	require.Equal(t, http.StatusOK, h.take(alice, newKey(), b1).Code)
	h.clk.Advance(time.Minute)
	c1 := h.published(carol, 50) // carol's, cancelled
	require.Equal(t, http.StatusOK, h.cancel(carol, newKey(), c1).Code)

	p, got := h.mineIDs(alice, "mine=posted")
	assert.Equal(t, []string{a3, a2, a1}, got)
	assert.Equal(t, 3, *p.Total)
	for _, it := range p.Items {
		assert.Equal(t, alice, it.Poster.Id)
	}
	p, got = h.mineIDs(alice, "mine=taken")
	assert.Equal(t, []string{b1}, got)
	assert.Equal(t, 1, *p.Total)
	_, got = h.mineIDs(bob, "mine=posted")
	assert.Equal(t, []string{b1}, got)
	_, got = h.mineIDs(bob, "mine=taken")
	assert.Equal(t, []string{a2}, got)
	_, got = h.mineIDs(carol, "mine=posted")
	assert.Equal(t, []string{c1}, got)
	_, got = h.mineIDs(carol, "mine=taken")
	assert.Empty(t, got)

	// a user with no bounty of its own
	nobody := h.user()
	for _, m := range []string{"posted", "taken"} {
		p, got = h.mineIDs(nobody, "mine="+m)
		assert.Empty(t, got, m)
		assert.NotNil(t, p.Items, m)
		assert.Equal(t, 0, *p.Total, m)
		assert.False(t, p.HasMore, m)
	}

	// combined with status, mode, sort, domain and paging
	_, got = h.mineIDs(alice, "mine=posted&status=open")
	assert.Equal(t, []string{a3, a1}, got)
	_, got = h.mineIDs(alice, "mine=posted&mode=human")
	assert.Equal(t, []string{a2, a1}, got)
	_, got = h.mineIDs(alice, "mine=posted&sort=reward_desc")
	assert.Equal(t, []string{a2, a3, a1}, got)
	_, got = h.mineIDs(alice, "mine=posted&sort=deadline_asc")
	assert.Equal(t, []string{a1, a2, a3}, got) // deadline = publish time + 48 h
	_, got = h.mineIDs(alice, "mine=taken&status=in_progress&domain=health")
	assert.Equal(t, []string{b1}, got)
	_, got = h.mineIDs(alice, "mine=taken&status=open")
	assert.Empty(t, got)
	_, got = h.mineIDs(alice, "mine=posted&domain=finance")
	assert.Empty(t, got)
	p, got = h.mineIDs(alice, "mine=posted&page=2&page_size=2")
	assert.Equal(t, []string{a1}, got)
	assert.Equal(t, 3, *p.Total)
	assert.False(t, p.HasMore)

	// without mine the hall is public and the same for everyone
	_, pub := h.listIDs("", "")
	_, asAlice := h.listIDs(alice, "")
	assert.Equal(t, pub, asAlice)
	assert.Contains(t, pub, c1)
}

// A taker that B8 excluded is no longer the taker: the bounty leaves its mine=taken list. An ended bounty stays in the
// list of its taker (B6 keeps taker_id).
func TestFR_BT_1_ListBountiesMineTakenEnded_Integration(t *testing.T) {
	h := newPastHarness(t) // the scan reads the whole namespace: see pastBase
	_, taker, id := h.inProgress(10)
	_, got := h.mineIDs(taker, "mine=taken")
	assert.Equal(t, []string{id}, got)
	h.clk.Advance(49 * time.Hour) // past the deadline without a submission: B6 refunds
	h.expire()
	require.Equal(t, "refunded", h.count2status(id))
	p, got := h.mineIDs(taker, "mine=taken")
	assert.Equal(t, []string{id}, got)
	assert.Equal(t, oapi.BountySummaryStatus("refunded"), p.Items[0].Status)
	_, got = h.mineIDs(taker, "mine=taken&status=refunded")
	assert.Equal(t, []string{id}, got)
}

// B8 reopens the bounty and excludes the taker: it is no longer the taker, so the bounty leaves its mine=taken list,
// and TakerOf reports ErrNoTaker.
func TestFR_BT_1_ListBountiesMineTakenExcluded_Integration(t *testing.T) {
	h := newHarness(t)
	_, taker, id, sub := h.submitted(10)
	_, got := h.mineIDs(taker, "mine=taken")
	assert.Equal(t, []string{id}, got)
	h.failRounds(id, taker, sub)
	require.Equal(t, "open", h.count2status(id))
	_, got = h.mineIDs(taker, "mine=taken")
	assert.Empty(t, got)
	_, err := h.bountyTaker(id)
	assert.True(t, errors.Is(err, ErrNoTaker), err)
}

// CI-O-004: mine needs a login. A guest gets 401 LOGIN_REQUIRED (docs/conventions.md §7: no token on an operation
// that is not guest-callable) for either value, also combined with other filters; a forged token is 401
// UNAUTHENTICATED as on the public hall; a malformed mine is 400 before the login check.
func TestFR_BT_1_ListBountiesMineGuest_Integration(t *testing.T) {
	h := newHarness(t)
	for _, q := range []string{"mine=posted", "mine=taken", "mine=posted&status=open&mode=human&sort=reward_desc"} {
		w := h.call(context.Background(), http.MethodGet, "/api/v1/bounties?"+q, "", "", nil)
		require.Equal(t, http.StatusUnauthorized, w.Code, q)
		assert.Equal(t, string(oapi.LOGINREQUIRED), errCode(t, w), q)
	}
	w := h.call(context.Background(), http.MethodGet, "/api/v1/bounties?mine=posted", "not-a-token", "", nil)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, string(oapi.UNAUTHENTICATED), errCode(t, w))
	w = h.call(context.Background(), http.MethodGet, "/api/v1/bounties?mine=everyone", "", "", nil)
	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Equal(t, []string{"mine"}, errFields(t, w))
}

// The mine list holds one connection: with a pool of 2 connections, 12 concurrent requests all answer 200
// (AGENTS.md §8).
func TestFR_BT_1_ListBountiesMinePoolBound_Integration(t *testing.T) {
	h := buildHarnessPool(t, true, 2)
	poster := h.user()
	h.fund(poster, 100)
	h.published(poster, 10)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	codes := make([]int, 12)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			q := []string{"mine=posted&sort=reward_desc", "mine=taken&sort=deadline_asc", "mode=human&sort=newest"}[i%3]
			codes[i] = h.call(ctx, http.MethodGet, "/api/v1/bounties?domain=health&"+q, poster, "", nil).Code
		}(i)
	}
	wg.Wait()
	for i, c := range codes {
		assert.Equal(t, http.StatusOK, c, "request %d", i)
	}
}

// bountyTaker calls TakerOf on its own transaction.
func (h *harness) bountyTaker(id string) (TakerRef, error) {
	var r TakerRef
	err := db.InTx(context.Background(), h.pool, func(tx pgx.Tx) error {
		var err error
		r, err = TakerOf(context.Background(), tx, id)
		return err
	})
	return r, err
}

// CI-B-016 (2), option (a): TakerOf gives the taker and the claim of a completed bounty, ErrNoTaker for a bounty
// without a taker, ErrBountyNotFound for an id that names no bounty (malformed included).
func TestFR_RV_6_TakerOf_Integration(t *testing.T) {
	h := newHarness(t)

	poster, taker, id := h.awaitingAcceptance(10)
	require.Equal(t, http.StatusOK, h.accept(poster, newKey(), id).Code)
	require.Equal(t, "completed", h.count2status(id))
	var claim string
	require.NoError(t, h.pool.QueryRow(context.Background(), `SELECT claim_id FROM bounties WHERE id=$1`, id).Scan(&claim))
	r, err := h.bountyTaker(id)
	require.NoError(t, err)
	assert.Equal(t, TakerRef{TakerID: taker, ClaimID: claim}, r)

	_, open := h.openBounty(10)
	_, err = h.bountyTaker(open)
	assert.True(t, errors.Is(err, ErrNoTaker), err)
	assert.False(t, errors.Is(err, ErrBountyNotFound))

	for _, missing := range []string{ids.NewULID(), "", "not-a-ulid", id + "X"} {
		_, err = h.bountyTaker(missing)
		assert.True(t, errors.Is(err, ErrBountyNotFound), "%q: %v", missing, err)
	}
}

// TakerOf runs on the caller's transaction and takes no second connection: on a pool of 1 connection, called
// inside an open transaction, it answers (AGENTS.md §8).
func TestFR_RV_6_TakerOfOnCallerTx_Integration(t *testing.T) {
	h := buildHarnessPool(t, true, 1)
	_, taker, id := h.inProgress(10)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var r TakerRef
	require.NoError(t, db.InTx(ctx, h.pool, func(tx pgx.Tx) error {
		var err error
		r, err = TakerOf(ctx, tx, id)
		return err
	}))
	assert.Equal(t, taker, r.TakerID)
}
