package main

// Agent B: `worker seed-reviewers [domain]` (`make seed-reviewers`), development only. It makes SeedReviewerCount
// users who are eligible reviewers and arbitrators in one domain, so the owner and agent a1 can try review and
// arbitration on the host before real users have earned it: both switches on, reputation ≥ 80 in that domain, at
// least 5 votes on record, status normal. It prints their logins (new random passwords on every run).
//
// Refused unless YT_ENV is exactly "dev" or "ci" (config.Production, fail closed). Running it again reuses the same
// users (by e-mail), sets new passwords and tops up only what is missing, so it is safe to repeat.
//
// The reputation comes from account.ApplyDevSeedReputation with the dev-only reason dev_seed (ref_type seed), so the
// score is still the sum of reputation_events; ApplyReputation refuses that reason, and the function refuses
// production again. The votes are on closed panels of one folded seed claim per domain, which neither the hot list
// nor search shows. These rows are fixtures inserted directly: no claim or review event rows and no outbox rows are
// written (docs/state-machines.md §0 rule 2 is about real transitions; nothing consumes these), CI-B-016 (6).

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
)

const (
	cmdSeedReviewers = "seed-reviewers"
	// SeedReviewerCount is enough for a review panel of 3 and an arbitration panel of 3 that excludes the parties.
	SeedReviewerCount = 6
	seedReputation    = 85 // ≥ arbitration.min_reputation (80) ≥ review.min_reputation (60)
	seedReviews       = 5  // = arbitration.min_reviews
	seedDefaultDomain = "technology"
)

var seedDomains = []string{"livelihood", "health", "technology", "finance", "education", "culture_sports", "politics", "rule_of_law", "other"}

func init() {
	registerCommand(cmdSeedReviewers, runSeedReviewers)
}

func runSeedReviewers(ctx context.Context, d Deps) error {
	if d.Cfg.Production {
		return fmt.Errorf("%s: refused: YT_ENV must be dev or ci, this is production (got %q)", cmdSeedReviewers, d.Cfg.Env)
	}
	domain := seedDefaultDomain
	if len(os.Args) > 3 {
		return fmt.Errorf("usage: worker %s [domain]", cmdSeedReviewers)
	}
	if len(os.Args) == 3 {
		domain = os.Args[2]
	}
	if !slices.Contains(seedDomains, domain) {
		return fmt.Errorf("usage: worker %s [domain], domain one of %s", cmdSeedReviewers, strings.Join(seedDomains, ", "))
	}
	h := account.NewHasher(account.DefaultHashParams, runtime.GOMAXPROCS(0))
	logins, err := seedReviewers(ctx, d.Pool, h, d.Cfg.Production, domain, "", time.Now())
	if err != nil {
		return err
	}
	printSeedLogins(os.Stdout, domain, logins)
	return nil
}

// seedLogin is one seeded reviewer as printed.
type seedLogin struct {
	UserID, Nickname, Email, Password string
	Score, Reviews                    int64
}

// seedPassword returns 16 random characters with at least one letter and one digit (E39).
func seedPassword() (string, error) {
	const alphabet = "abcdefghjkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	b := make([]byte, 14)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return "Rv" + string(b[:12]) + "7" + string(b[12:13]), nil
}

// seedReviewers seeds the users of domain. tag ([A-Za-z0-9]{0,5}) goes into their nicknames and e-mails: "" for the
// command, a random one in tests, so a test does not leave the command's users behind in a shared database.
func seedReviewers(ctx context.Context, pool *pgxpool.Pool, h *account.Hasher, production bool, domain, tag string, now time.Time) ([]seedLogin, error) {
	logins := make([]seedLogin, SeedReviewerCount)
	hashes := make([]string, SeedReviewerCount)
	for i := range logins {
		pw, err := seedPassword()
		if err != nil {
			return nil, err
		}
		if hashes[i], err = h.Hash(ctx, pw); err != nil { // before the transaction: argon2id takes a while
			return nil, err
		}
		logins[i] = seedLogin{
			Nickname: fmt.Sprintf("rv%s_%s_%d", tag, domain, i+1),
			Email:    fmt.Sprintf("seed%s.reviewer%d.%s@yourtrust.test", strings.ToLower(tag), i+1, strings.ReplaceAll(domain, "_", "-")),
			Password: pw,
		}
	}
	err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
		for i := range logins {
			id, err := seedUser(ctx, tx, logins[i], hashes[i], now)
			if err != nil {
				return err
			}
			logins[i].UserID = id
		}
		claimID, err := seedClaim(ctx, tx, domain, logins[0].UserID, now)
		if err != nil {
			return err
		}
		for i := range logins {
			if err := seedUserReputation(ctx, tx, &logins[i], production, domain, now); err != nil {
				return err
			}
			if err := seedUserReviews(ctx, tx, &logins[i], claimID, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", cmdSeedReviewers, err)
	}
	return logins, nil
}

func seedUser(ctx context.Context, tx pgx.Tx, l seedLogin, hash string, now time.Time) (string, error) {
	var id string
	err := tx.QueryRow(ctx, `SELECT id FROM users WHERE email = $1`, l.Email).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		id = ids.NewULID()
		_, err = tx.Exec(ctx, `INSERT INTO users (id, nickname, email, password_hash, kind, created_at, updated_at)
			VALUES ($1, $2, $3, $4, 'human', $5, $5)`, id, l.Nickname, l.Email, hash, now)
		if err != nil {
			return "", fmt.Errorf("user %s: %w", l.Email, err)
		}
	} else if err != nil {
		return "", fmt.Errorf("user %s: %w", l.Email, err)
	}
	_, err = tx.Exec(ctx, `UPDATE users SET password_hash = $2, is_reviewer = true, is_arbitrator = true, status = 'normal',
		banned_reason = NULL, version = version + 1, updated_at = $3 WHERE id = $1`, id, hash, now)
	if err != nil {
		return "", fmt.Errorf("user %s: %w", l.Email, err)
	}
	return id, nil
}

// seedClaim returns the folded seed claim of domain, creating it on the first run.
func seedClaim(ctx context.Context, tx pgx.Tx, domain, creatorID string, now time.Time) (string, error) {
	title := "[开发种子] 评审员练习说法 " + domain
	var id string
	err := tx.QueryRow(ctx, `SELECT id FROM claims WHERE title = $1 AND domain = $2::text ORDER BY id LIMIT 1`, title, domain).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("seed claim: %w", err)
	}
	id = ids.NewULID()
	_, err = tx.Exec(ctx, `INSERT INTO claims (id, title, domain, creator_id, status, created_at, updated_at, last_activity_at)
		VALUES ($1, $2, $3::text, $4, 'folded', $5, $5, $5)`, id, title, domain, creatorID, now)
	if err != nil {
		return "", fmt.Errorf("seed claim: %w", err)
	}
	return id, nil
}

func seedUserReputation(ctx context.Context, tx pgx.Tx, l *seedLogin, production bool, domain string, now time.Time) error {
	out, err := account.ApplyDevSeedReputation(ctx, tx, production, now, l.UserID, domain, seedReputation)
	if err != nil {
		return fmt.Errorf("reputation of %s: %w", l.Email, err)
	}
	l.Score = out.Score
	return nil
}

func seedUserReviews(ctx context.Context, tx pgx.Tx, l *seedLogin, claimID string, now time.Time) error {
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM review_votes WHERE reviewer_id = $1 AND status = 'voted'`, l.UserID).Scan(&l.Reviews); err != nil {
		return fmt.Errorf("reviews of %s: %w", l.Email, err)
	}
	for ; l.Reviews < seedReviews; l.Reviews++ {
		panelID := ids.NewULID()
		if _, err := tx.Exec(ctx, `INSERT INTO review_panels (id, claim_id, status, created_at, updated_at) VALUES ($1, $2, 'closed', $3, $3)`,
			panelID, claimID, now); err != nil {
			return fmt.Errorf("seed panel: %w", err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO review_votes (id, panel_id, reviewer_id, status, decision, reason, voted_at, created_at, updated_at)
			VALUES ($1, $2, $3, 'voted', 'insufficient', '开发种子数据', $4, $4, $4)`, ids.NewULID(), panelID, l.UserID, now); err != nil {
			return fmt.Errorf("seed vote: %w", err)
		}
	}
	return nil
}

func printSeedLogins(w io.Writer, domain string, logins []seedLogin) {
	_, _ = fmt.Fprintf(w, "seed-reviewers: %d reviewers and arbitrators in domain %s (development only; passwords are new on every run)\n", len(logins), domain)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "nickname\temail\tpassword\tuser_id\treputation\treviews")
	for _, l := range logins {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%d\n", l.Nickname, l.Email, l.Password, l.UserID, l.Score, l.Reviews)
	}
	_ = tw.Flush()
}
