package ledger

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/AryaII/yourtrust/server/internal/platform/auth/authtest"
	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/logging"
)

// CI-C-004 (1): in production (MockGateway false, the result of an unset or unknown YT_ENV) the page and the pay
// action do not exist: the engine's 404, before any database access (this engine has no pool).
func TestFR_AC_3_MockGatewayOffInProduction(t *testing.T) {
	log := logging.NewTo(io.Discard, "api-server", "error")
	e := httpx.NewEngine(log)
	httpx.Mount(e, []httpx.Module{Module(Deps{
		Clock: clock.Real{}, Gates: authtest.Gates(&authtest.Accounts{}), Log: log,
		GatewaySecret: []byte("prod-secret"), PayURL: MockGatewayPath, MockGateway: false, // gitleaks:allow
	})})
	order := ids.NewULID()
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, MockGatewayPath + "/" + order},
		{http.MethodPost, MockGatewayPath + "/" + order + "/pay"},
	} {
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		assert.Equal(t, http.StatusNotFound, w.Code, tc.path)
		assert.NotContains(t, w.Body.String(), "支付", tc.path)
	}
}
