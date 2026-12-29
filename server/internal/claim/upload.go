package claim

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"github.com/AryaII/yourtrust/server/internal/platform/auth"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/httpx"
	"github.com/AryaII/yourtrust/server/internal/platform/idempotency"
	"github.com/AryaII/yourtrust/server/internal/platform/jsonx"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// Uploader signs material uploads (presignUpload). *MinIOMaterials is the production one.
type Uploader interface {
	PresignUpload(ctx context.Context, userID string, purpose Purpose, mime string, size int64) (Upload, error)
}

// FilenameMax is PresignRequest.filename maxLength (characters).
const FilenameMax = 200

// maxPresignBody bounds presignUpload bodies (a 200-character file name of up to 4 UTF-8 bytes, JSON-escaped).
const maxPresignBody = 4 << 10

// errUploadsUnavailable: no object store is configured. The contract lists no 503 for presignUpload (CI-B-007);
// conventions §4 maps a dependency that is down to 503.
var errUploadsUnavailable = yterr.New(http.StatusServiceUnavailable, oapi.SERVICEUNAVAILABLE, "暂时不能上传材料，请填写来源链接")

// PresignInput is a validated presignUpload body.
type PresignInput struct {
	Filename, Mime string
	Size           int64
	Purpose        Purpose // evidence when absent (CI-B-030 (5))
}

// ParsePresign validates a presignUpload body (PresignRequest): filename 1–200 characters without control
// characters (it only labels the upload; the stored key never contains it), mime one of the four accepted types,
// size_bytes an integer 1 to 10 485 760, purpose absent (evidence), evidence or certification (CI-B-030 (5)). Every
// field error is listed.
func ParsePresign(body []byte) (PresignInput, error) {
	obj, ok := jsonx.Object(body)
	if !ok {
		return PresignInput{}, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"})
	}
	var in PresignInput
	var fields []yterr.FieldError
	bad := func(field, rule, msg string) {
		fields = append(fields, yterr.FieldError{Field: field, Rule: rule, Message: msg})
	}
	if v, ok := jsonx.String(obj["filename"]); !ok || strings.TrimSpace(v) == "" || utf8.RuneCountInString(v) > FilenameMax {
		bad("filename", "length", fmt.Sprintf("文件名须为 1 到 %d 个字", FilenameMax))
	} else if hasTextControl(v) || strings.ContainsAny(v, "\n\t") {
		bad("filename", "charset", "文件名不能包含控制字符")
	} else {
		in.Filename = v
	}
	if v, ok := jsonx.String(obj["mime"]); ok && MaterialMIMEs[v] {
		in.Mime = v
	} else {
		bad("mime", "enum", "只能上传 JPEG、PNG、WebP 图片或 PDF")
	}
	if n, ok := jsonx.IntLiteral(string(obj["size_bytes"])); ok && n >= 1 && n <= MaxMaterialBytes {
		in.Size = n
	} else {
		bad("size_bytes", "range", "文件大小须为 1 字节到 10 MB")
	}
	in.Purpose = PurposeEvidence
	if raw, ok := obj["purpose"]; ok {
		v, isStr := jsonx.String(raw)
		if p, known := ParsePurpose(v); isStr && known {
			in.Purpose = p
		} else {
			bad("purpose", "enum", "上传用途只能是 evidence 或 certification")
		}
	}
	if len(fields) > 0 {
		return PresignInput{}, yterr.Validation(fields[0].Message, fields...)
	}
	return in, nil
}

// presignUpload: POST /uploads/presign → 200 PresignResponse. Active: a banned account gets 403 ACCOUNT_BANNED. Not
// x-idempotent: it stores nothing (each call signs a new key under the caller's prefix of the purpose). The client
// PUTs the file with the returned headers, then sends object_key in material_keys; createEvidence (evidence keys) or
// createCertification (certification keys) verifies the object.
func (h *handlers) presignUpload(c *gin.Context) {
	p, _ := auth.FromContext(c.Request.Context())
	body, err := idempotency.ReadBody(c, maxPresignBody+1)
	if err != nil {
		httpx.WriteError(c, yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"}))
		return
	}
	if len(body) > maxPresignBody {
		httpx.WriteError(c, yterr.Validation("请求内容过长", yterr.FieldError{Field: "body", Rule: "max_bytes", Message: "请求内容过长"}))
		return
	}
	in, err := ParsePresign(body)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	if h.svc.Uploads == nil {
		httpx.WriteError(c, errUploadsUnavailable)
		return
	}
	// CI-B-007 (4): 30 links per user per hour. Only a request that would get a link counts: an invalid body or a
	// missing object store does not use up the user's quota. The slot is taken before signing, so the rare failed
	// signing (local, no network) still uses one; giving it back would let parallel requests pass the limit.
	if ok, wait := h.limit.Allow(c.Request.Context(), "presign", p.UserID, PresignPerHour, time.Hour); !ok {
		httpx.WriteError(c, yterr.ErrRateLimited.WithHeader("Retry-After", RetryAfter(wait)))
		return
	}
	up, err := h.svc.Uploads.PresignUpload(c.Request.Context(), p.UserID, in.Purpose, in.Mime, in.Size)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, oapi.PresignResponse{
		ObjectKey: up.Key, UploadUrl: up.URL, Method: oapi.PUT, Headers: up.Headers, ExpiresIn: int(up.Expires.Seconds()),
	})
}
