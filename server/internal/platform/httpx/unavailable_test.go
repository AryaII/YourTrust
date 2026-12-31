package httpx

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// TestCI_O_016_WriteErrorMapsTimeouts: an error that ends in a deadline (the wait for a pool connection, or a statement
// that the deadline cut off) is 503 SERVICE_UNAVAILABLE, wrapped or not, also inside yterr.ErrInternal; any other
// error stays 500 INTERNAL, and a deliberate module error keeps its own status even when its cause is a deadline.
func TestCI_O_016_WriteErrorMapsTimeouts(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		status int
		code   oapi.ErrorCode
	}{
		{"bare deadline", context.DeadlineExceeded, http.StatusServiceUnavailable, oapi.SERVICEUNAVAILABLE},
		{"wrapped deadline", fmt.Errorf("get claim: %w", context.DeadlineExceeded), http.StatusServiceUnavailable, oapi.SERVICEUNAVAILABLE},
		{"internal wrapping a deadline", yterr.ErrInternal.Wrap(fmt.Errorf("x: %w", context.DeadlineExceeded)), http.StatusServiceUnavailable, oapi.SERVICEUNAVAILABLE},
		{"other error", errors.New("boom"), http.StatusInternalServerError, oapi.INTERNAL},
		{"internal", yterr.ErrInternal.Wrap(errors.New("boom")), http.StatusInternalServerError, oapi.INTERNAL},
		{"module error with a deadline cause", yterr.ErrNotFound.Wrap(context.DeadlineExceeded), http.StatusNotFound, oapi.NOTFOUND},
		// a context cancelled while the client is still there is our own doing: a bug, not an overload
		{"cancelled, client still there", fmt.Errorf("x: %w", context.Canceled), http.StatusInternalServerError, oapi.INTERNAL},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := gin.New()
			e.GET("/x", func(c *gin.Context) { WriteError(c, tc.err) })
			w := do(e, http.MethodGet, "/x", nil)
			require.Equal(t, tc.status, w.Code)
			require.Equal(t, string(tc.code), body(t, w)["code"])
		})
	}
}

// TestCI_O_016_ClientGoneIsNot500: the client (or Nginx at proxy_read_timeout) went away while the request waited for
// a connection: the request context is cancelled and the line of the access log says 503, not 500 (our bug).
func TestCI_O_016_ClientGoneIsNot500(t *testing.T) {
	e := gin.New()
	e.GET("/x", func(c *gin.Context) { WriteError(c, fmt.Errorf("account status: %w", c.Request.Context().Err())) })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodGet, "/x", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	require.Equal(t, string(oapi.SERVICEUNAVAILABLE), body(t, w)["code"])
}
