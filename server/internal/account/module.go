package account

import (
	"crypto/hmac"
	"crypto/sha256"
	"log/slog"
	"runtime"

	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/account/accountdb"
	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
)

// Deps are the handles the account module needs; cmd/api builds them.
type Deps struct {
	Pool     *pgxpool.Pool
	Redis    *goredis.Client // revocation list (required for refresh/logout), login lock (falls back to memory)
	NS       ns.NS
	Clock    clock.Clock
	Verifier auth.Verifier // checks access tokens on getMe
	// LogoutVerifier checks the access token of logout: the same checks as Verifier without the per-user request limit
	// (CI-O-012 (1)); nil: Verifier.
	LogoutVerifier auth.Verifier
	Gates          auth.Gates // getSettings: Required; updateSettings: Active (banned → 403 ACCOUNT_BANNED)
	Log            *slog.Logger
	JWTSecret      []byte              // YT_JWT_SECRET, the same key auth.JWT verifies with
	Hasher         *Hasher             // nil: DefaultHashParams with GOMAXPROCS parallel hashes; tests pass TestHashParams
	IPLimit        RateLimiter         // register and login: auth.ip_per_minute per client address, each (NFR-SEC); nil: no limit (module tests)
	Reviews        ReviewCounts        // switchArbitrator: completed reviews (module review through cmd/api); nil: NoReviewCounts
	Authors        AuthorCounts        // getUserProfile: claims_count, evidences_count (module claim through cmd/api); nil: NoAuthorCounts
	Pending        PendingArbitrations // UserMe.pending_as_arbitrator, pending_as_party and their sum (module arbitration via cmd/api); nil: absent
	Unread         UnreadNotifications // UserMe.unread_notifications (module notification through cmd/api); nil: absent
	Ratings        ServiceRatings      // PublicProfile.service_rating (module bounty through cmd/api); nil: absent
	// CertDetailKey is the 32-byte key of certifications.detail_enc (config.Config.CertDetailKeyBytes, CI-B-030 (2));
	// another length: createCertification answers 503 (cmd/api refuses to start first).
	CertDetailKey []byte
	CertMaterials CertMaterials // createCertification's materials (module claim through cmd/api); nil: NoCertMaterials
	CertTickets   CertTickets   // the back office's seam (CI-B-030 (3)); nil: NoCertTickets
}

// NewService builds the account service from deps.
func NewService(d Deps) *Service {
	h := d.Hasher
	if h == nil {
		h = NewHasher(DefaultHashParams, runtime.GOMAXPROCS(0))
	}
	return &Service{
		Q: accountdb.New(d.Pool), Pool: d.Pool, Hasher: h, Tokens: &Tokens{Secret: d.JWTSecret, Clock: d.Clock},
		Revoked: &Revocations{Redis: d.Redis, NS: d.NS},
		Guard:   &LoginGuard{Redis: d.Redis, NS: d.NS, Clock: d.Clock, Log: d.Log, Key: guardKey(d.JWTSecret)},
		Params:  params.New(d.Pool, d.Clock), Clock: d.Clock, Log: d.Log,
		Reviews: reviewCounts(d.Reviews), Authors: authorCounts(d.Authors), Pending: d.Pending,
		Unread: d.Unread, Ratings: d.Ratings, Detail: detailSealer(d.CertDetailKey),
		CertMaterials: certMaterials(d.CertMaterials), Tickets: certTickets(d.CertTickets),
	}
}

// detailSealer is nil for a key that is not 32 bytes (createCertification then answers 503).
func detailSealer(key []byte) *DetailSealer {
	s, err := NewDetailSealer(key)
	if err != nil {
		return nil
	}
	return s
}

func logoutVerifier(d Deps) auth.Verifier {
	if d.LogoutVerifier == nil {
		return d.Verifier
	}
	return d.LogoutVerifier
}

func certMaterials(m CertMaterials) CertMaterials {
	if m == nil {
		return NoCertMaterials{}
	}
	return m
}

func certTickets(t CertTickets) CertTickets {
	if t == nil {
		return NoCertTickets{}
	}
	return t
}

func authorCounts(a AuthorCounts) AuthorCounts {
	if a == nil {
		return NoAuthorCounts{}
	}
	return a
}

func reviewCounts(r ReviewCounts) ReviewCounts {
	if r == nil {
		return NoReviewCounts{}
	}
	return r
}

// guardKey derives the login-guard HMAC key from the JWT secret (one secret to manage; a derived key, so the JWT
// key itself is never used for a second purpose).
func guardKey(secret []byte) []byte {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte("yourtrust login-guard subject v1"))
	return m.Sum(nil)
}

// Module returns the registration of this module; cmd/api mounts it.
func Module(d Deps) httpx.Module {
	svc := NewService(d)
	h := &handlers{svc: svc, ipLimit: d.IPLimit, params: svc.Params,
		idem: &idempotency.Service{Pool: d.Pool, Redis: d.Redis, NS: d.NS, Clock: d.Clock, Log: d.Log}}
	return httpx.Module{Name: "account", Register: func(r *httpx.Routes) { h.routes(r, d.Verifier, logoutVerifier(d), d.Gates) }}
}
