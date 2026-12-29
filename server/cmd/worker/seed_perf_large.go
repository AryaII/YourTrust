package main

// Agent D (a3): the large seed size of `worker seed-perf` (`make perf-seed SIZE=large`) and its removal
// (`make perf-clean`), CI-O-009 (3), CI-D-018 (a). Development only, like the rest of seed-perf.
//
// 500 claims say little about the read routes: every table fits in memory and a sequential scan does not show. The
// large size adds perf/config.json seed.large.claims claims (100 000) with the rows the four read routes touch: the
// bound source of each (lookup hit), likes, comments and evidence (claim detail), and the search index (rebuilt from
// PostgreSQL by the same claim.ESIndex.Rebuild as `make es-reindex`). The 500 claims made through the real API stay;
// the bulk is inserted directly (the exception of CI-D-014 (5)): no event rows, no outbox, nothing consumes them.
//
// The set is recognised by its authors alone: seed.large.authors dedicated users (perflarge_uNNNN) create every claim
// of it and nothing else, so `-clean-large` finds exactly these claims. Each batch is one transaction that writes
// claims [start, end) with all their rows, in order, so the claims present are always 0..count-1 and an interrupted
// run continues where it stopped.
//
// Evidence (CI-B-029 (1)): seed.large.evidence_per_claim items per claim, by as many different authors of the set,
// never the claim's own creator. `-clean-large` tells the evidence it seeded from any other by three marks together:
// the author is one of the set's authors (who create nothing outside the set), the body starts with
// perfLargeEvidenceMark, and the item has no material. Any other evidence on a large claim, and any row that refers
// to a seeded item (a material, tip, report or ticket), still makes it refuse.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/lookup"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

const (
	perfSizeDefault = "default"
	perfSizeLarge   = "large"
	// perfLargeTag goes into the nicknames and e-mails of the large set's authors (perflarge_u0000).
	perfLargeTag = "large"
	// perfLargeMark follows perfTitlePrefix in a large claim's title, before its number: "[压测] L000123 号：…".
	perfLargeMark = "L"
	// perfLargeSpreadHours spreads the claims' creation times over the last 90 days, one hour apart.
	perfLargeSpreadHours = 90 * 24
	// perfLargeEvidenceMark starts the body of every evidence item of the large set, before its claim's number.
	perfLargeEvidenceMark = "压测证据 L"
)

// perfLargeConfig is perf/config.json seed.large.
type perfLargeConfig struct {
	Claims           int `json:"claims"`
	Authors          int `json:"authors"`
	LikesPerClaim    int `json:"likes_per_claim"`
	CommentsPerClaim int `json:"comments_per_claim"`
	EvidencePerClaim int `json:"evidence_per_claim"`
	Batch            int `json:"batch"`
}

func (c perfSeedConfig) validateLarge() error {
	l := c.Large
	voters := c.Users - c.Authors
	switch {
	case l.Claims < 1 || l.Claims > 999999:
		return fmt.Errorf("seed.large.claims %d: must be 1..999999", l.Claims)
	case l.Authors < 1 || l.Authors > 9999:
		return fmt.Errorf("seed.large.authors %d: must be 1..9999", l.Authors)
	case l.LikesPerClaim < 0 || l.LikesPerClaim > voters:
		return fmt.Errorf("seed.large.likes_per_claim %d: must be 0..users-authors", l.LikesPerClaim)
	case l.CommentsPerClaim < 0 || l.CommentsPerClaim > 20:
		return fmt.Errorf("seed.large.comments_per_claim %d: must be 0..20", l.CommentsPerClaim)
	case l.EvidencePerClaim < 0 || l.EvidencePerClaim > 20 || l.EvidencePerClaim > l.Authors-1:
		// different authors, none of them the claim's creator
		return fmt.Errorf("seed.large.evidence_per_claim %d: must be 0..20 and below seed.large.authors", l.EvidencePerClaim)
	case l.Batch < 1 || l.Batch > 20000:
		return fmt.Errorf("seed.large.batch %d: must be 1..20000", l.Batch)
	}
	return nil
}

// perfPlaces make the large set's page titles vary more than the default 40 topics (8 terms × 5 suffixes × 10
// places = 400), so a lookup miss's pg_trgm search does not match a quarter of the table.
var perfPlaces = []string{"北京", "上海", "广州", "深圳", "成都", "杭州", "武汉", "西安", "南京", "重庆"}

// perfLargeClaimSpec is large claim n (0-based). author is an index into the large set's authors.
func perfLargeClaimSpec(cfg perfSeedConfig, n int) (title, topic, url, domain string, author int) {
	nt := len(cfg.SearchTerms)
	term := cfg.SearchTerms[n%nt]
	place := perfPlaces[(n/nt)%len(perfPlaces)]
	suffix := perfSuffixes[(n/(nt*len(perfPlaces)))%len(perfSuffixes)]
	topic = "网传" + place + term + suffix
	title = fmt.Sprintf("%s%s%06d 号：%s", perfTitlePrefix, perfLargeMark, n, topic)
	url = fmt.Sprintf("https://%s/large/%06d", cfg.Host, n)
	return title, topic, url, perfDomains[n%len(perfDomains)], n % cfg.Large.Authors
}

// perfLargeEvidenceSpec is evidence item j of large claim n: its author (an index into the large set's authors, the
// (j+1)-th after the claim's creator, so the items of one claim have different authors and none is the creator), its
// stance (support and refute alternate, starting differently on odd and even claims), body and source.
func perfLargeEvidenceSpec(cfg perfSeedConfig, n, j int) (author int, stance, body, url string) {
	_, topic, claimURL, _, creator := perfLargeClaimSpec(cfg, n)
	stance = "support"
	if (n+j)%2 == 1 {
		stance = "refute"
	}
	body = fmt.Sprintf("%s%06d-%d：关于“%s”，来源页面的原文与通报见链接。", perfLargeEvidenceMark, n, j, topic)
	return (creator + 1 + j) % cfg.Large.Authors, stance, body, fmt.Sprintf("%s/evidence/%d", claimURL, j)
}

// perfLargeIndex is the number n of a large claim's title, or -1.
func perfLargeIndex(title string) int {
	rest, ok := strings.CutPrefix(title, perfTitlePrefix+perfLargeMark)
	if !ok {
		return -1
	}
	num, _, ok := strings.Cut(rest, " ")
	if !ok {
		return -1
	}
	n, err := strconv.Atoi(num)
	if err != nil || n < 0 {
		return -1
	}
	return n
}

// SeedLarge inserts the large claims that are missing (voters are the seed file's users from index authors on) and
// returns all of them, in order, as seed-file claims. Author is -1 on these: they are not created by a user of the
// seed file (perf/s3_hot_vote.js then takes user 0, an author of other claims, as its checker). tag as in Seed.
func (s *perfSeeder) SeedLarge(ctx context.Context, cfg perfSeedConfig, voterIDs []string, tag string, now time.Time) ([]perfClaim, int, error) {
	if err := cfg.validateLarge(); err != nil {
		return nil, 0, err
	}
	if len(voterIDs) < cfg.Large.LikesPerClaim || len(voterIDs) == 0 {
		return nil, 0, fmt.Errorf("large seed: %d voters for %d likes per claim", len(voterIDs), cfg.Large.LikesPerClaim)
	}
	authorIDs, err := upsertPerfUsers(ctx, s.Pool, cfg.Large.Authors, tag+perfLargeTag)
	if err != nil {
		return nil, 0, err
	}
	have, err := perfLargeClaimIDs(ctx, s.Pool, authorIDs)
	if err != nil {
		return nil, 0, err
	}
	if len(have) > cfg.Large.Claims {
		return nil, 0, fmt.Errorf("large seed: %d large claims exist, seed.large.claims is %d: make perf-clean first", len(have), cfg.Large.Claims)
	}
	inserted := 0
	for start := len(have); start < cfg.Large.Claims; start += cfg.Large.Batch {
		end := min(start+cfg.Large.Batch, cfg.Large.Claims)
		batch, err := insertPerfLargeBatch(ctx, s.Pool, cfg, authorIDs, voterIDs, start, end, now)
		if err != nil {
			return nil, 0, fmt.Errorf("large seed: claims %d..%d: %w", start, end-1, err)
		}
		have = append(have, batch...)
		inserted += end - start
	}
	out := make([]perfClaim, len(have))
	for n, id := range have {
		title, topic, url, _, _ := perfLargeClaimSpec(cfg, n)
		out[n] = perfClaim{ID: id, Title: title, Topic: topic, URL: url, Author: -1}
	}
	return out, inserted, nil
}

// perfLargeClaimIDs returns the ids of the large claims of authorIDs by their number, and checks that they are
// exactly the numbers 0..count-1 (each batch commits a whole range in order).
func perfLargeClaimIDs(ctx context.Context, pool *pgxpool.Pool, authorIDs []string) ([]string, error) {
	rows, err := pool.Query(ctx, `SELECT id, title, status FROM claims WHERE creator_id = ANY($1::bpchar[])`, authorIDs)
	if err != nil {
		return nil, fmt.Errorf("large claims: %w", err)
	}
	defer rows.Close()
	byN := map[int]string{}
	for rows.Next() {
		var id, title, status string
		if err := rows.Scan(&id, &title, &status); err != nil {
			return nil, fmt.Errorf("large claims: %w", err)
		}
		n := perfLargeIndex(title)
		if n < 0 {
			return nil, fmt.Errorf("large claims: %s (%q) is not a large seed claim but its author is a large seed author", strings.TrimSpace(id), title)
		}
		if status == "folded" {
			return nil, fmt.Errorf("large claim %d (%s) is folded: it would fail every load request on it; make perf-clean and seed again", n, strings.TrimSpace(id))
		}
		byN[n] = strings.TrimSpace(id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("large claims: %w", err)
	}
	out := make([]string, len(byN))
	for n := range out {
		if out[n] = byN[n]; out[n] == "" {
			return nil, fmt.Errorf("large claims: %d exist but number %d is missing: make perf-clean and seed again", len(byN), n)
		}
	}
	return out, nil
}

// insertPerfLargeBatch writes large claims [start, end) with their bound sources, likes, comments and evidence in one
// transaction, every statement on that transaction. It returns their ids in order.
func insertPerfLargeBatch(ctx context.Context, pool *pgxpool.Pool, cfg perfSeedConfig, authorIDs, voterIDs []string, start, end int, now time.Time) ([]string, error) {
	n := end - start
	l := cfg.Large
	var (
		cID, cTitle, cDomain, cAuthor = make([]string, n), make([]string, n), make([]string, n), make([]string, n)
		cAt                           = make([]time.Time, n)
		sID, sHash, sURL              = make([]string, n), make([]string, n), make([]string, n)
		vID, vClaim, vUser            []string
		vAt                           []time.Time
		mID, mClaim, mUser, mBody     []string
		mAt                           []time.Time
		eID, eClaim, eUser, eStance   []string
		eBody, eURL                   []string
		eAt                           []time.Time
	)
	for i := range n {
		k := start + i
		title, _, url, domain, author := perfLargeClaimSpec(cfg, k)
		norm, err := lookup.NormalizeURL(url, nil)
		if err != nil {
			return nil, fmt.Errorf("source of claim %d: %w", k, err)
		}
		// the newest claim is an hour old, so its likes and comments (minutes after it) are never in the future
		at := now.Add(-time.Duration(k%perfLargeSpreadHours+1) * time.Hour)
		cID[i], cTitle[i], cDomain[i], cAuthor[i], cAt[i] = ids.NewULID(), title, domain, authorIDs[author], at
		sID[i], sHash[i], sURL[i] = ids.NewULID(), norm.URLHash, norm.URL
		for j := range l.LikesPerClaim {
			vID = append(vID, ids.NewULID())
			vClaim = append(vClaim, cID[i])
			vUser = append(vUser, voterIDs[(k*l.LikesPerClaim+j)%len(voterIDs)])
			vAt = append(vAt, at.Add(time.Duration(j+1)*time.Minute))
		}
		for j := range l.CommentsPerClaim {
			mID = append(mID, ids.NewULID())
			mClaim = append(mClaim, cID[i])
			mUser = append(mUser, voterIDs[(k*l.CommentsPerClaim+j+1)%len(voterIDs)])
			mBody = append(mBody, fmt.Sprintf("压测评论 L%06d-%d：来源是哪里？", k, j))
			mAt = append(mAt, at.Add(time.Duration(j+1)*time.Minute))
		}
		for j := range l.EvidencePerClaim {
			author, stance, body, url := perfLargeEvidenceSpec(cfg, k, j)
			eID = append(eID, ids.NewULID())
			eClaim = append(eClaim, cID[i])
			eUser = append(eUser, authorIDs[author])
			eStance = append(eStance, stance)
			eBody = append(eBody, body)
			eURL = append(eURL, url)
			eAt = append(eAt, at.Add(time.Duration(j+1)*time.Minute))
		}
	}
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO claims (id, title, domain, creator_id, vote_count, comment_count, evidence_count, created_at, updated_at, last_activity_at)
			SELECT c.id, c.title, c.domain::yt_domain, c.creator, $5, $6, $8, c.at, c.at, c.at
			FROM unnest($1::text[], $2::text[], $3::text[], $4::text[], $7::timestamptz[]) AS c(id, title, domain, creator, at)`,
			cID, cTitle, cDomain, cAuthor, l.LikesPerClaim, l.CommentsPerClaim, cAt, l.EvidencePerClaim); err != nil {
			return fmt.Errorf("claims: %w", err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO claim_sources (id, claim_id, url_hash, url, bound_by, created_at, updated_at)
			SELECT s.id, s.claim, s.hash, s.url, s.author, s.at, s.at
			FROM unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::timestamptz[]) AS s(id, claim, hash, url, author, at)`,
			sID, cID, sHash, sURL, cAuthor, cAt); err != nil {
			return fmt.Errorf("claim_sources: %w", err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO votes (id, claim_id, user_id, kind, value, created_at, updated_at)
			SELECT v.id, v.claim, v.usr, 'like', 'like', v.at, v.at
			FROM unnest($1::text[], $2::text[], $3::text[], $4::timestamptz[]) AS v(id, claim, usr, at)`,
			vID, vClaim, vUser, vAt); err != nil {
			return fmt.Errorf("votes: %w", err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO comments (id, claim_id, user_id, body, created_at, updated_at)
			SELECT m.id, m.claim, m.usr, m.body, m.at, m.at
			FROM unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::timestamptz[]) AS m(id, claim, usr, body, at)`,
			mID, mClaim, mUser, mBody, mAt); err != nil {
			return fmt.Errorf("comments: %w", err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO evidences (id, claim_id, author_id, stance, body, source_url, created_at, updated_at)
			SELECT e.id, e.claim, e.usr, e.stance, e.body, e.url, e.at, e.at
			FROM unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::timestamptz[]) AS e(id, claim, usr, stance, body, url, at)`,
			eID, eClaim, eUser, eStance, eBody, eURL, eAt); err != nil {
			return fmt.Errorf("evidences: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return cID, nil
}

// errPerfLargeInUse is returned by CleanLarge when something outside the large set refers to it.
var errPerfLargeInUse = errors.New("the large seed set is in use")

// CleanLarge deletes the large set of tag. It first checks the whole set in one statement and refuses, deleting
// nothing, when any other row refers to one of its claims, comments or seeded evidence items (evidence it did not
// seed, review panels, bounties, arbitrations, AI tasks and traces, favourites, reports, tickets, approvals, and
// materials and tips of seeded evidence): those carry points or state, and a load seed never deletes them. Then, per
// batch of claims, in one transaction, it checks that batch again (a row added meanwhile stops it there; the claims
// are locked FOR UPDATE, so no evidence can be added to them until the batch commits) and deletes their seeded
// evidence, votes, comments, bound sources and the claims. The authors stay
// (a later large seed reuses them). It returns the number of claims deleted, also together with an error.
func (s *perfSeeder) CleanLarge(ctx context.Context, tag string, batch int) (int, error) {
	authorIDs, err := existingPerfUsers(ctx, s.Pool, tag+perfLargeTag)
	if err != nil || len(authorIDs) == 0 {
		return 0, err
	}
	// The whole set first, in one statement: a reference anywhere stops the clean before anything is deleted.
	all, err := perfLargeClaimsOf(ctx, s.Pool, authorIDs, 0)
	if err != nil || len(all) == 0 {
		return 0, err
	}
	used, err := perfLargeRefs(ctx, s.Pool, all, authorIDs)
	if err != nil {
		return 0, err
	}
	if len(used) > 0 {
		return 0, fmt.Errorf("%w: rows of %s refer to its claims or comments; nothing was deleted", errPerfLargeInUse, strings.Join(used, ", "))
	}
	deleted := 0
	for {
		var claimIDs []string
		err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			var err error
			if claimIDs, err = perfLargeClaimsOf(ctx, tx, authorIDs, batch); err != nil || len(claimIDs) == 0 {
				return err
			}
			// again per batch, under the row locks: a reference added since the check above
			used, err := perfLargeRefs(ctx, tx, claimIDs, authorIDs)
			if err != nil {
				return err
			}
			if len(used) > 0 {
				return fmt.Errorf("%w: rows of %s were added during the clean; nothing of this batch was deleted (%d claims deleted before it)",
					errPerfLargeInUse, strings.Join(used, ", "), deleted)
			}
			// one literal statement each: SQL is never built at run time (TestNfrSec_SQLIsParameterised). The evidence
			// is deleted with the same three marks as the check: should one ever be missed, the claim's foreign key
			// fails the batch below instead of losing a row.
			if _, err := tx.Exec(ctx, `DELETE FROM evidences WHERE claim_id = ANY($1::bpchar[])
				AND author_id = ANY($2::bpchar[]) AND starts_with(body, $3) AND NOT has_material`,
				claimIDs, authorIDs, perfLargeEvidenceMark); err != nil {
				return fmt.Errorf("evidences: %w", err)
			}
			if _, err := tx.Exec(ctx, `DELETE FROM votes WHERE claim_id = ANY($1::bpchar[])`, claimIDs); err != nil {
				return fmt.Errorf("votes: %w", err)
			}
			if _, err := tx.Exec(ctx, `DELETE FROM comments WHERE claim_id = ANY($1::bpchar[])`, claimIDs); err != nil {
				return fmt.Errorf("comments: %w", err)
			}
			if _, err := tx.Exec(ctx, `DELETE FROM claim_sources WHERE claim_id = ANY($1::bpchar[])`, claimIDs); err != nil {
				return fmt.Errorf("claim_sources: %w", err)
			}
			if _, err := tx.Exec(ctx, `DELETE FROM claims WHERE id = ANY($1::bpchar[])`, claimIDs); err != nil {
				return fmt.Errorf("claims: %w", err)
			}
			return nil
		})
		if err != nil {
			return deleted, err
		}
		if len(claimIDs) == 0 {
			return deleted, nil
		}
		deleted += len(claimIDs)
	}
}

// perfLargeQuerier is a pool or a transaction.
type perfLargeQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// perfLargeClaimsOf returns the ids of the large claims of authorIDs (their title must be a large one too: defence
// in depth), at most limit of them (0: all), locked FOR UPDATE when q is a transaction.
func perfLargeClaimsOf(ctx context.Context, q perfLargeQuerier, authorIDs []string, limit int) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT id FROM claims WHERE creator_id = ANY($1::bpchar[]) AND starts_with(title, $2)
		ORDER BY id LIMIT NULLIF($3::int, 0) FOR UPDATE`, authorIDs, perfTitlePrefix+perfLargeMark, limit)
	if err != nil {
		return nil, fmt.Errorf("large claims: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// perfLargeRefs names the tables whose rows refer to one of claimIDs, to a comment on one of them, or to an evidence
// item the seed wrote on one of them; and "evidences" when one of them has evidence the seed did not write (an
// author outside authorIDs, a body without perfLargeEvidenceMark, or material).
func perfLargeRefs(ctx context.Context, q perfLargeQuerier, claimIDs, authorIDs []string) ([]string, error) {
	rows, err := q.Query(ctx, `WITH c AS (SELECT unnest($1::bpchar[]) AS id),
		m AS (SELECT id FROM comments WHERE claim_id IN (SELECT id FROM c)),
		e AS (SELECT id, (author_id = ANY($2::bpchar[]) AND starts_with(body, $3) AND NOT has_material) AS seeded
		      FROM evidences WHERE claim_id IN (SELECT id FROM c))
		SELECT r.t FROM (VALUES
		  ('evidences',         EXISTS (SELECT 1 FROM e WHERE NOT e.seeded)),
		  ('evidence_materials', EXISTS (SELECT 1 FROM evidence_materials WHERE evidence_id IN (SELECT id FROM e))),
		  ('tips',              EXISTS (SELECT 1 FROM tips             WHERE evidence_id IN (SELECT id FROM e))),
		  ('review_panels',     EXISTS (SELECT 1 FROM review_panels    WHERE claim_id IN (SELECT id FROM c))),
		  ('bounties',          EXISTS (SELECT 1 FROM bounties         WHERE claim_id IN (SELECT id FROM c))),
		  ('arbitrations',      EXISTS (SELECT 1 FROM arbitrations     WHERE claim_id IN (SELECT id FROM c))),
		  ('ai_summary_tasks',  EXISTS (SELECT 1 FROM ai_summary_tasks WHERE claim_id IN (SELECT id FROM c))),
		  ('ai_traces',         EXISTS (SELECT 1 FROM ai_traces        WHERE claim_id IN (SELECT id FROM c))),
		  ('favourites',        EXISTS (SELECT 1 FROM favourites       WHERE target_id IN (SELECT id FROM c))),
		  ('reports',           EXISTS (SELECT 1 FROM reports          WHERE target_id IN (SELECT id FROM c UNION ALL SELECT id FROM m UNION ALL SELECT id FROM e))),
		  ('tickets',           EXISTS (SELECT 1 FROM tickets          WHERE target_id IN (SELECT id FROM c UNION ALL SELECT id FROM m UNION ALL SELECT id FROM e))),
		  ('approval_requests', EXISTS (SELECT 1 FROM approval_requests WHERE target_id IN (SELECT id FROM c UNION ALL SELECT id FROM m)))
		) AS r(t, used) WHERE r.used`, claimIDs, authorIDs, perfLargeEvidenceMark)
	if err != nil {
		return nil, fmt.Errorf("large set references: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// existingPerfUsers returns the ids of the perf users of tag that exist, without creating any: exactly the e-mails
// upsertPerfUsers gives them (perf<tag>.uNNNN@yourtrust.test), never another account whose e-mail starts the same.
func existingPerfUsers(ctx context.Context, pool *pgxpool.Pool, tag string) ([]string, error) {
	pattern := "^" + regexp.QuoteMeta("perf"+strings.ToLower(tag)+".u") + `[0-9]{4}@yourtrust\.test$`
	rows, err := pool.Query(ctx, `SELECT id FROM users WHERE email ~ $1`, pattern)
	if err != nil {
		return nil, fmt.Errorf("perf users: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("perf users: %w", err)
	}
	for i := range out {
		out[i] = strings.TrimSpace(out[i])
	}
	return out, nil
}
