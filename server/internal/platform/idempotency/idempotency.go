package idempotency

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/db"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency/idemdb"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// Header names.
const (
	HeaderKey      = "Idempotency-Key"
	HeaderReplayed = "Idempotent-Replayed"
)

// Retention of a key (docs/conventions.md §6: at least 7 days).
const Retention = 7 * 24 * time.Hour

// InFlightTTL bounds the Redis in-flight mark if the process dies before releasing it.
const InFlightTTL = 30 * time.Second

var keyRe = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)

// Errors of the flow. The Chinese wording is a draft (docs/contract-issues.md CI-038).
var (
	ErrKeyRequired = yterr.New(http.StatusBadRequest, oapi.IDEMPOTENCYKEYREQUIRED, "请求缺少幂等键，请刷新页面后重试")
	ErrInProgress  = yterr.New(http.StatusConflict, oapi.REQUESTINPROGRESS, "请求正在处理中，请稍候")
	ErrKeyReused   = yterr.New(http.StatusUnprocessableEntity, oapi.IDEMPOTENCYKEYREUSED, "该幂等键已用于另一个请求")
)

// ValidKey reports whether k is a well-formed Idempotency-Key (8–64 chars of [A-Za-z0-9_-]).
func ValidKey(k string) bool { return keyRe.MatchString(k) }

// RequestHash is sha256(method \n path \n canonical JSON body), hex. Canonical = decoded and re-encoded, so key
// order and white space do not matter; numbers keep their literal text.
func RequestHash(method, path string, body []byte) (string, error) {
	canon := []byte{}
	if len(bytes.TrimSpace(body)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			return "", err
		}
		var err error
		if canon, err = json.Marshal(v); err != nil {
			return "", err
		}
	}
	h := sha256.New()
	h.Write([]byte(method + "\n" + path + "\n"))
	h.Write(canon)
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Request identifies one idempotent call.
type Request struct {
	UserID string // "" for callers without a user (webhooks)
	Key    string
	Hash   string
}

// Response is what the caller sends back.
type Response struct {
	Status   int
	Body     []byte
	Replayed bool
}

// Func is the business operation. It runs inside tx and returns the success status and body.
type Func func(ctx context.Context, tx pgx.Tx) (status int, body any, err error)

// Service runs Funcs under an idempotency key.
type Service struct {
	Pool  db.Beginner
	Redis *goredis.Client // optional accelerator
	NS    ns.NS
	Clock clock.Clock
	Log   *slog.Logger
}

var release = goredis.NewScript(`if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("DEL", KEYS[1]) end return 0`)

// Run executes fn at most once per (user, key) and replays the stored response afterwards.
func (s *Service) Run(ctx context.Context, r Request, fn Func) (Response, error) {
	if !ValidKey(r.Key) {
		return Response{}, ErrKeyRequired
	}
	if s.Redis != nil {
		scope := r.UserID
		if scope == "" {
			scope = "-"
		}
		lk := s.NS.RedisKey("idem", scope, r.Key)
		token := ids.NewULID()
		ok, err := s.Redis.SetNX(ctx, lk, token, InFlightTTL).Result()
		switch {
		case err != nil:
			s.warn(ctx, "idempotency: redis unavailable, PostgreSQL only", err)
		case !ok:
			return Response{}, ErrInProgress
		default:
			defer func() {
				// a fresh context: the request context may already be cancelled
				rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
				defer cancel()
				if err := release.Run(rctx, s.Redis, []string{lk}, token).Err(); err != nil {
					s.warn(ctx, "idempotency: release in-flight mark", err)
				}
			}()
		}
	}

	var out Response
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		q := idemdb.New(tx)
		var uid *string
		if r.UserID != "" {
			uid = &r.UserID
		}
		rowID, err := q.ClaimKey(ctx, idemdb.ClaimKeyParams{
			ID: ids.NewULID(), UserID: uid, Key: r.Key, RequestHash: r.Hash, ExpiresAt: s.Clock.Now().Add(Retention),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			prev, gerr := q.GetKey(ctx, idemdb.GetKeyParams{UserScope: r.UserID, Key: r.Key})
			if gerr != nil {
				return fmt.Errorf("idempotency lookup: %w", gerr)
			}
			if prev.RequestHash != r.Hash {
				return ErrKeyReused
			}
			if prev.State != "done" || prev.ResponseStatus == nil {
				return ErrInProgress
			}
			out = Response{Status: int(*prev.ResponseStatus), Body: prev.ResponseBody, Replayed: true}
			return nil
		}
		if err != nil {
			return fmt.Errorf("idempotency claim: %w", err)
		}
		status, body, err := fn(ctx, tx)
		if err != nil {
			return err
		}
		if status < 200 || status > 299 {
			return fmt.Errorf("idempotency: only 2xx responses are stored, got %d", status)
		}
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		st := int32(status) //nolint:gosec // 200 <= status <= 299, checked above
		if err := q.CompleteKey(ctx, idemdb.CompleteKeyParams{ID: rowID, ResponseStatus: &st, ResponseBody: raw}); err != nil {
			return fmt.Errorf("idempotency complete: %w", err)
		}
		out = Response{Status: status, Body: raw}
		return nil
	})
	if err != nil {
		return Response{}, err
	}
	return out, nil
}

// Querier is what Lookup needs from Pool: a *pgxpool.Pool has it.
type Querier = idemdb.DBTX

// Lookup is the read-only first look at a key (CI-B-032 (a)), for a caller that must do slow work outside any
// transaction (asking the object store) before Run. It uses one pooled read and opens no transaction:
//
//   - malformed key → ErrKeyRequired;
//   - a finished key with the same request hash → found, with the stored response to replay (Replayed: true);
//   - a key bound to another request hash → ErrKeyReused (422);
//   - otherwise (never seen, or not finished) → not found: do the slow work, then call Run, which decides races
//     exactly as before. Two concurrent first requests may both get "not found" and both do the slow work; only
//     one of them runs fn.
//
// Lookup never takes the Redis in-flight mark; Run does. It must not be called inside a transaction (AGENTS.md §8).
func (s *Service) Lookup(ctx context.Context, r Request) (Response, bool, error) {
	if !ValidKey(r.Key) {
		return Response{}, false, ErrKeyRequired
	}
	q, ok := s.Pool.(Querier)
	if !ok {
		return Response{}, false, errors.New("idempotency lookup: the pool cannot run queries")
	}
	prev, err := idemdb.New(q).GetKey(ctx, idemdb.GetKeyParams{UserScope: r.UserID, Key: r.Key})
	if errors.Is(err, pgx.ErrNoRows) {
		return Response{}, false, nil
	}
	if err != nil {
		return Response{}, false, fmt.Errorf("idempotency lookup: %w", err)
	}
	if prev.RequestHash != r.Hash {
		return Response{}, false, ErrKeyReused
	}
	if prev.State != "done" || prev.ResponseStatus == nil {
		return Response{}, false, nil // only a transaction that has not committed holds such a row: Run waits for it
	}
	return Response{Status: int(*prev.ResponseStatus), Body: prev.ResponseBody, Replayed: true}, true, nil
}

func (s *Service) warn(ctx context.Context, msg string, err error) {
	if s.Log != nil {
		s.Log.WarnContext(ctx, msg, "err", err.Error())
	}
}

// Handle is the Gin glue: it reads the header and the body, runs fn under the key of userID, and writes either the
// (possibly replayed) response or the error body. The body is restored on the request so fn's caller can bind it.
func (s *Service) Handle(c *gin.Context, userID string, body []byte, fn Func) {
	r, err := FromRequest(c, userID, body)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	resp, err := s.Run(c.Request.Context(), r, fn)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	Write(c, resp)
}

// FromRequest reads the Idempotency-Key header and fingerprints the request (method, path, body) for userID:
// 400 IDEMPOTENCY_KEY_REQUIRED for a missing or malformed key, 400 VALIDATION_FAILED for a body that is not JSON.
// Handle uses it; a caller of Lookup and Run uses it directly (README, "Slow work before the transaction").
func FromRequest(c *gin.Context, userID string, body []byte) (Request, error) {
	key := c.GetHeader(HeaderKey)
	if !ValidKey(key) {
		return Request{}, ErrKeyRequired
	}
	hash, err := RequestHash(c.Request.Method, c.Request.URL.Path, body)
	if err != nil {
		return Request{}, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON"})
	}
	return Request{UserID: userID, Key: key, Hash: hash}, nil
}

// Write sends resp, with Idempotent-Replayed: true when it is a replay.
func Write(c *gin.Context, resp Response) {
	if resp.Replayed {
		c.Header(HeaderReplayed, "true")
	}
	c.Data(resp.Status, "application/json; charset=utf-8", resp.Body)
}

// ReadBody reads the whole request body (bounded) and puts it back for later readers.
func ReadBody(c *gin.Context, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(c.Request.Body, limit))
	if err != nil {
		return nil, err
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(b))
	return b, nil
}
