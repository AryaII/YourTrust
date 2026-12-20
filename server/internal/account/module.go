package account

import (
	"log/slog"
	"runtime"

	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/account/accountdb"
	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/params"
)

// Deps are the handles the account module needs; cmd/api builds them.
type Deps struct {
	Pool      *pgxpool.Pool
	Redis     *goredis.Client // revocation list (required for refresh/logout), login lock (falls back to memory)
	NS        ns.NS
	Clock     clock.Clock
	Verifier  auth.Verifier // checks access tokens on logout and getMe
	Log       *slog.Logger
	JWTSecret []byte  // YT_JWT_SECRET, the same key auth.JWT verifies with
	Hasher    *Hasher // nil: DefaultHashParams with GOMAXPROCS parallel hashes; tests pass TestHashParams
}

// NewService builds the account service from deps.
func NewService(d Deps) *Service {
	h := d.Hasher
	if h == nil {
		h = NewHasher(DefaultHashParams, runtime.GOMAXPROCS(0))
	}
	return &Service{
		Q: accountdb.New(d.Pool), Hasher: h, Tokens: &Tokens{Secret: d.JWTSecret, Clock: d.Clock},
		Revoked: &Revocations{Redis: d.Redis, NS: d.NS},
		Guard:   &LoginGuard{Redis: d.Redis, NS: d.NS, Clock: d.Clock, Log: d.Log},
		Params:  params.New(d.Pool, d.Clock), Clock: d.Clock, Log: d.Log,
	}
}

// Module returns the registration of this module; cmd/api mounts it.
func Module(d Deps) httpx.Module {
	h := &handlers{svc: NewService(d)}
	return httpx.Module{Name: "account", Register: func(r *httpx.Routes) { h.routes(r, d.Verifier) }}
}
