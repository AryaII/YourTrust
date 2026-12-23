package ledger

import (
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/AryaII/yourtrust/server/internal/platform/config"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// The mock payment gateway page (docs/contract-issues.md CI-C-004 (1), closes CI-038 (1)). TopupOrder.pay_url points
// here. The page shows the order and one 「支付」 button; pressing it makes the server build the gateway callback,
// sign it with YT_GATEWAY_SECRET and run the same Callback as POST /topup/{order_id}/callback, so the browser never
// holds the secret. Mounted only when config.MockGateway is true (YT_ENV dev or ci; fail closed): in production the
// routes do not exist and answer the engine's 404.
//
// The page has no login: a real gateway page does not know our user either, and paying only ever credits the
// order's owner. The gateway reference is derived from the order id, so a second press, a reload or two tabs credit
// once (the paid branch of Callback, E43).

// MockGatewayPath is the route prefix of the page, the same constant YT_MOCK_GATEWAY_URL defaults to. Changing that
// variable may only put an origin in front of this path (config.DefaultMockGatewayURL).
const MockGatewayPath = config.DefaultMockGatewayURL

// mockRefPrefix + order id is the gateway_ref of a mock payment (≤ 64 characters).
const mockRefPrefix = "mock-"

// pageZone shows times in Beijing time (docs/conventions.md §2, CI-C-004 (3)).
var pageZone = time.FixedZone("UTC+8", 8*3600)

type mockGateway struct {
	svc *Service
	log *slog.Logger
}

func (m *mockGateway) routes(r *gin.RouterGroup) {
	r.GET(MockGatewayPath+"/:order_id", m.page)
	r.POST(MockGatewayPath+"/:order_id/pay", m.pay)
}

type pageData struct {
	ID, Status, Expires, Message string
	AmountCNY                    int32
	Points                       int64
	Payable, Found               bool
}

var pageTmpl = template.Must(template.New("pay").Parse(`<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>模拟支付 - 有据 YourTrust</title>
<style>body{font-family:sans-serif;max-width:28rem;margin:3rem auto;padding:0 1rem}dt{color:#666}dd{margin:0 0 .6rem}
button{font-size:1.1rem;padding:.5rem 2rem}.msg{padding:.6rem;background:#fff4e5}</style></head><body>
<h1>模拟支付网关</h1>
<p>开发环境专用，不会产生真实扣款。</p>
{{if .Message}}<p class="msg" role="status">{{.Message}}</p>{{end}}
{{if .Found}}<dl>
<dt>订单号</dt><dd>{{.ID}}</dd>
<dt>金额</dt><dd>{{.AmountCNY}} 元</dd>
<dt>到账积分</dt><dd>{{.Points}}</dd>
<dt>状态</dt><dd>{{.Status}}</dd>
<dt>支付截止（北京时间）</dt><dd>{{.Expires}}</dd>
</dl>
{{if .Payable}}<form method="post" action="/mock-gateway/topup/{{.ID}}/pay"><button type="submit">支付</button></form>
{{else}}<p>可以关闭本页，回到有据查看余额。</p>{{end}}{{end}}
</body></html>
`))

func statusText(o topupOrder, now time.Time) (string, bool) {
	switch {
	case o.Status == "paid":
		return "已支付", false
	case o.Status == "closed", !now.Before(o.ExpiresAt):
		return "已关闭（超时未支付）", false
	}
	return "待支付", true
}

func (m *mockGateway) render(c *gin.Context, status int, d pageData) {
	h := c.Writer.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
	c.Status(status)
	if err := pageTmpl.Execute(c.Writer, d); err != nil {
		m.log.ErrorContext(c.Request.Context(), "mock gateway page", "err", err)
	}
}

// show renders the order with an optional message.
func (m *mockGateway) show(c *gin.Context, status int, msg string) {
	o, err := m.svc.gatewayOrder(c.Request.Context(), c.Param("order_id"))
	if errors.Is(err, yterr.ErrNotFound) {
		m.render(c, http.StatusNotFound, pageData{Message: "订单不存在"})
		return
	}
	if err != nil {
		m.log.ErrorContext(c.Request.Context(), "mock gateway order", "err", err)
		m.render(c, http.StatusInternalServerError, pageData{Message: "服务暂时不可用，请稍后重试"})
		return
	}
	st, payable := statusText(o, m.svc.Clock.Now())
	m.render(c, status, pageData{
		ID: o.ID, Status: st, Expires: o.ExpiresAt.In(pageZone).Format("2006-01-02 15:04:05"), Message: msg,
		AmountCNY: o.AmountCNY, Points: o.Points, Payable: payable, Found: true,
	})
}

// page: GET /mock-gateway/topup/{order_id}.
func (m *mockGateway) page(c *gin.Context) { m.show(c, http.StatusOK, "") }

// pay: POST /mock-gateway/topup/{order_id}/pay. Signs and applies the callback, then shows the order again
// (303 to the page on success, so a reload does not post twice; a second post would credit nothing anyway).
func (m *mockGateway) pay(c *gin.Context) {
	id := c.Param("order_id")
	ref := mockRefPrefix + id
	cb := oapi.TopupCallback{GatewayRef: ref, Status: "success", Signature: Signature(m.svc.GatewaySecret, id, ref, "success")}
	_, err := m.svc.Callback(c.Request.Context(), id, cb)
	var e *yterr.Error
	switch {
	case err == nil:
		c.Redirect(http.StatusSeeOther, MockGatewayPath+"/"+id)
	case errors.As(err, &e) && e.Status == http.StatusNotFound:
		m.render(c, http.StatusNotFound, pageData{Message: "订单不存在"})
	case errors.As(err, &e) && e.Status < http.StatusInternalServerError:
		m.show(c, e.Status, e.Message)
	default:
		m.log.ErrorContext(c.Request.Context(), "mock gateway pay", "err", err)
		m.render(c, http.StatusInternalServerError, pageData{Message: "服务暂时不可用，请稍后重试"})
	}
}
