package main

// FR-AC-8 guest mode (访客模式), server side: guests have no token and no server state. The operations whose OpenAPI
// `security` includes `{}` (or is empty) are guest-callable; every other operation answers a request without a token
// with 401 LOGIN_REQUIRED "完整功能请登录" (E14) before any handler, database or Redis work (docs/conventions.md §7).
//
// The tests walk every route the API really mounts (wire, as serve does) and check it against api/openapi.yaml, so a
// route added by a later feature is covered without editing this file.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/AryaII/yourtrust/server/internal/account"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/config"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
)

// guestReads are the reads FR-AC-8 opens to guests (PRD 3.7 FR-AC-8, conventions §7): hot list, bounty hall, claim
// detail with its evidence and comment lists, keyword search, and the side-panel page lookup (FR-PL-1..3).
var guestReads = []string{"getHotClaims", "listBounties", "getClaim", "listEvidences", "listComments", "searchClaims", "lookupClaims"}

// loginOnly are operations FR-AC-8 and E14 name as "the client shows the login prompt": vote, comment, evidence,
// bind a page (E14), publish a bounty, bounty detail, wallet, top-up, getMe.
var loginOnly = []string{"castVote", "createComment", "createEvidence", "bindClaimSource", "createClaim", "createBounty", "getBounty",
	"getWallet", "createTopup", "getMe", "logout"}

type contractOp struct {
	ID    string
	Guest bool
	Op    *openapi3.Operation
}

type contract struct {
	doc *openapi3.T
	ops map[string]contractOp // "METHOD /api/v1/path/{param}" → operation
	ids map[string]contractOp // operationId → operation
}

func loadContract(t *testing.T) *contract {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("..", "..", "..", "api", "openapi.yaml"))
	require.NoError(t, err)
	doc, err := openapi3.NewLoader().LoadFromFile(path)
	require.NoError(t, err)
	c := &contract{doc: doc, ops: map[string]contractOp{}, ids: map[string]contractOp{}}
	for p, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			sec := doc.Security
			if op.Security != nil {
				sec = *op.Security
			}
			guest := len(sec) == 0
			for _, req := range sec {
				if len(req) == 0 {
					guest = true
				}
			}
			co := contractOp{ID: op.OperationID, Guest: guest, Op: op}
			c.ops[strings.ToUpper(method)+" "+p] = co
			c.ids[op.OperationID] = co
		}
	}
	return c
}

var ginParam = regexp.MustCompile(`[:*]([A-Za-z0-9_]+)`)

// contractPath turns the Gin template /api/v1/topup/:order_id into the OpenAPI template /api/v1/topup/{order_id}.
func contractPath(ginPath string) string { return ginParam.ReplaceAllString(ginPath, "{$1}") }

// concretePath fills every path parameter with a well-formed ULID that names nothing.
func concretePath(ginPath string) string { return ginParam.ReplaceAllString(ginPath, ids.NewULID()) }

// mountedRoute is one route of the real engine with its contract operation.
type mountedRoute struct {
	Method, Path string
	Op           contractOp
}

func (r mountedRoute) String() string { return r.Op.ID + " (" + r.Method + " " + r.Path + ")" }

// Admin reports a route of the admin API (/admin/api/v1, aud=admin), which guest mode does not cover.
func (r mountedRoute) Admin() bool { return strings.HasPrefix(r.Path, "/admin/") }

// mountedRoutes returns every route of e under the API prefixes and fails for a route the contract does not have.
func mountedRoutes(t *testing.T, e *gin.Engine, c *contract) []mountedRoute {
	t.Helper()
	var out []mountedRoute
	for _, ri := range e.Routes() {
		if !strings.HasPrefix(ri.Path, "/api/v1/") && !strings.HasPrefix(ri.Path, "/admin/api/v1/") {
			continue
		}
		op, ok := c.ops[ri.Method+" "+contractPath(ri.Path)]
		if !ok {
			t.Errorf("route %s %s is mounted but not in api/openapi.yaml", ri.Method, ri.Path)
			continue
		}
		out = append(out, mountedRoute{Method: ri.Method, Path: ri.Path, Op: op})
	}
	require.NotEmpty(t, out, "no API routes mounted")
	return out
}

const testSecret = "fr-ac-8-test-secret-at-least-32-bytes-long"

// newEngine mounts every module the way serve does (wire). pool and rdb may be nil for tests that never pass the gate.
func newEngine(cfg config.Config, pool *pgxpool.Pool, rdb *goredis.Client, nsp ns.NS, clk clock.Clock) *gin.Engine {
	log := logging.NewTo(io.Discard, "api-server", "error")
	e := httpx.NewEngine(log)
	httpx.Mount(e, wire(cfg, pool, rdb, nsp, clk, log))
	return e
}

type errBody struct {
	Code      string         `json:"code"`
	Message   string         `json:"message"`
	RequestID string         `json:"request_id"`
	Details   map[string]any `json:"details"`
}

// randomAddr is a private address unlikely to repeat between runs within a minute: the per-address limit keys live in
// the shared namespace Redis.
func randomAddr() string {
	return fmt.Sprintf("10.%d.%d.%d", rand.IntN(256), rand.IntN(256), 1+rand.IntN(254))
}

// call sends method path with a JSON body, an Idempotency-Key and the given Authorization header ("" = none).
func call(e http.Handler, method, path, authz string) (*httptest.ResponseRecorder, errBody) {
	var body io.Reader
	if method != http.MethodGet && method != http.MethodDelete {
		raw := `{}`
		if path == "/api/v1/auth/logout" {
			// body mode with a refresh token that Logout ignores, so the bearer alone decides: an empty one would be
			// cookie mode, 401 without X-YT-Client: web and a cookie (CI-O-012 (2))
			raw = `{"refresh_token":"not-a-token"}`
		}
		body = bytes.NewReader([]byte(raw))
	}
	req := httptest.NewRequest(method, path, body).WithContext(context.Background())
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "fr-ac-8-"+ids.NewULID())
	// a fresh client address per call: register and login are limited per address in the shared namespace Redis,
	// and repeated runs from httptest's fixed 192.0.2.1 would test the limiter instead of the handler
	req.RemoteAddr = randomAddr() + ":5000"
	if authz != "" {
		req.Header.Set("Authorization", authz)
	}
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	var eb errBody
	_ = json.Unmarshal(w.Body.Bytes(), &eb)
	return w, eb
}

// checkErrorBody validates a non-2xx body against the contract's Error schema and checks that the operation
// declares the status it answered.
func checkErrorBody(t *testing.T, c *contract, r mountedRoute, w *httptest.ResponseRecorder) {
	t.Helper()
	var v any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &v), "%s: body is not JSON", r)
	require.NoError(t, c.doc.Components.Schemas["Error"].Value.VisitJSON(v), "%s: body does not match the Error schema", r)
	require.NotNil(t, r.Op.Op.Responses.Status(w.Code), "%s: the contract does not declare status %d", r, w.Code)
}

// TestFR_AC_8_E14_GuestWritesNeedLogin walks every mounted route. Login-only operations answer a request without a
// token with 401 LOGIN_REQUIRED "完整功能请登录" (E14: the client opens the login prompt) and a bad or wrong-audience
// token with 401 UNAUTHENTICATED. Guest-callable operations never answer LOGIN_REQUIRED. No database or Redis is
// configured: a login-only route that reached its handler would panic or answer something else.
// refreshCredential are guest-callable operations that authenticate by a refresh token in the body or the cookie
// (CI-O-012 (2); adminRefresh, CI-A-035). The walkers send none (`{}` is cookie mode without X-YT-Client: web), so their 401
// UNAUTHENTICATED refuses that credential, never a bearer token; the cookie tests are in internal/account and internal/adminauth.
var refreshCredential = map[string]bool{"refreshToken": true, "adminRefresh": true}

func TestFR_AC_8_E14_GuestWritesNeedLogin(t *testing.T) {
	c := loadContract(t)
	clk := clock.NewFake(time.Now().UTC().Truncate(time.Second))
	cfg := config.Config{JWTSecret: testSecret, GatewaySecret: testSecret}
	e := newEngine(cfg, nil, nil, ns.NS(""), clk)

	tok := &account.Tokens{Secret: []byte(testSecret), Clock: clk}
	pair, err := tok.Issue(ids.NewULID(), "human", 0, 7*24*time.Hour)
	require.NoError(t, err)
	otherKey := &account.Tokens{Secret: []byte(testSecret + "-other"), Clock: clk}
	forged, err := otherKey.Issue(ids.NewULID(), "human", 0, time.Hour)
	require.NoError(t, err)
	old := &account.Tokens{Secret: []byte(testSecret), Clock: clock.NewFake(clk.Now().Add(-time.Hour))}
	expired, err := old.Issue(ids.NewULID(), "human", 0, 7*24*time.Hour) // exp = 45 minutes ago
	require.NoError(t, err)

	var guests, gated int
	for _, r := range mountedRoutes(t, e, c) {
		path := concretePath(r.Path)
		if r.Op.Guest {
			guests++
			// Only the gate is checked here: without a database a guest handler may fail (a nil-pool panic becomes
			// 500 through Recovery). The integration test checks that guest routes answer below 500.
			w, eb := call(e, r.Method, path, "")
			require.NotEqual(t, "LOGIN_REQUIRED", eb.Code, "%s is guest-callable in the contract but asked for login", r)
			if refreshCredential[r.Op.ID] {
				require.Equal(t, "UNAUTHENTICATED", eb.Code, "%s: no refresh token in the body or cookie", r)
				continue
			}
			require.NotEqual(t, http.StatusUnauthorized, w.Code, "%s: a guest without a token got 401 (%s)", r, eb.Code)
			continue
		}
		gated++
		w, eb := call(e, r.Method, path, "")
		require.Equal(t, http.StatusUnauthorized, w.Code, "%s without a token", r)
		checkErrorBody(t, c, r, w)
		if r.Admin() {
			// The admin API (aud=admin, M7) has its own login (auth.Admin, CI-044): no token → 401 UNAUTHENTICATED,
			// a valid user-audience token (a logged-in non-admin) → 403 FORBIDDEN.
			require.Equal(t, "UNAUTHENTICATED", eb.Code, "%s without a token", r)
			w, eb = call(e, r.Method, path, "Bearer "+pair.Access)
			require.Equal(t, http.StatusForbidden, w.Code, "%s: a user-audience token on the admin gate", r)
			require.Equal(t, "FORBIDDEN", eb.Code, "%s: a user-audience token on the admin gate", r)
			continue
		}
		require.Equal(t, "LOGIN_REQUIRED", eb.Code, "%s without a token", r)
		require.Equal(t, "完整功能请登录", eb.Message, "%s: E14 wording", r)
		require.NotEmpty(t, eb.RequestID, "%s: request_id", r)

		for name, h := range map[string]string{
			"expired access token":      "Bearer " + expired.Access,
			"refresh token as access":   "Bearer " + pair.Refresh,
			"token signed with another": "Bearer " + forged.Access,
			"not a JWT":                 "Bearer not-a-jwt",
			"no Bearer scheme":          "Basic dXNlcjpwYXNz",
			"Bearer without a token":    "Bearer ",
		} {
			w, eb := call(e, r.Method, path, h)
			require.Equal(t, http.StatusUnauthorized, w.Code, "%s: %s", r, name)
			require.Equal(t, "UNAUTHENTICATED", eb.Code, "%s: %s", r, name)
			checkErrorBody(t, c, r, w)
		}
	}
	require.Positive(t, guests, "no guest-callable route mounted")
	require.Positive(t, gated, "no login-only route mounted")
	t.Logf("%d guest-callable and %d login-only routes checked", guests, gated)
}

// TestFR_AC_8_ContractGuestList pins the FR-AC-8 split in the contract itself, including operations whose routes are
// not mounted yet (FR-CL-x, FR-PL-x): the guest reads are open, the login-only operations are not and declare 401.
// When a later feature mounts one of them, TestFR_AC_8_E14_GuestWritesNeedLogin checks the route too.
func TestFR_AC_8_ContractGuestList(t *testing.T) {
	c := loadContract(t)
	for _, id := range guestReads {
		op, ok := c.ids[id]
		require.True(t, ok, "%s missing from the contract", id)
		require.True(t, op.Guest, "%s must be guest-callable (FR-AC-8)", id)
	}
	for _, id := range loginOnly {
		op, ok := c.ids[id]
		require.True(t, ok, "%s missing from the contract", id)
		require.False(t, op.Guest, "%s must need login (FR-AC-8)", id)
		require.NotNil(t, op.Op.Responses.Status(http.StatusUnauthorized), "%s must declare 401", id)
	}
	bind := c.ids["bindClaimSource"].Op
	spec, _ := bind.Extensions["x-spec-e"].([]any)
	require.Contains(t, spec, "E14", "bindClaimSource carries E14 (a guest pressing 就是这条 is not bound)")
}
