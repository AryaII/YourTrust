package claim

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/AryaII/yourtrust/server/internal/claim/claimdb"
	yterr "github.com/AryaII/yourtrust/server/internal/platform/errors"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/jsonx"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
	"github.com/AryaII/yourtrust/server/internal/platform/outbox"
)

// CommentMax is CreateCommentRequest.body maxLength and the comments.body check (characters, as char_length counts).
const CommentMax = 500

// ParseComment validates a createComment body: body is trimmed, 1–500 characters; a line break or tab may stay
// ("\r\n" becomes "\n"), other control characters are refused (U+0000 cannot even be stored in text).
func ParseComment(body []byte) (string, error) {
	obj, ok := jsonx.Object(body)
	if !ok {
		return "", yterr.Validation("请求格式不正确", yterr.FieldError{Field: "body", Rule: "json", Message: "请求体不是合法的 JSON 对象"})
	}
	bad := func(rule, msg string) error {
		return yterr.Validation("评论内容不正确", yterr.FieldError{Field: "body", Rule: rule, Message: msg})
	}
	lenMsg := fmt.Sprintf("评论须为 1 到 %d 个字", CommentMax)
	v, ok := jsonx.String(obj["body"])
	if !ok {
		return "", bad("length", lenMsg)
	}
	v = strings.TrimSpace(strings.ReplaceAll(v, "\r\n", "\n"))
	if n := utf8.RuneCountInString(v); n < 1 || n > CommentMax {
		return "", bad("length", lenMsg)
	}
	for _, r := range v {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return "", bad("charset", "评论不能包含控制字符")
		}
	}
	return v, nil
}

// commentCreated is the payload of comment.created (events/schemas/domain-events.v1.json). It never carries the
// body (AGENTS.md §8: no user text in logs or events beyond what the schema asks).
type commentCreated struct {
	CommentID string `json:"comment_id"`
	ClaimID   string `json:"claim_id"`
	UserID    string `json:"user_id"`
}

func comment(id, claimID, userID, nick, body string, at time.Time) oapi.Comment {
	c := oapi.Comment{Id: id, ClaimId: claimID, Body: body, CreatedAt: at.UTC()}
	c.User.Id, c.User.Nickname = userID, nick
	return c
}

// CreateComment stores userID's comment on claimID in tx with its comment.created outbox row. The claims row is read
// FOR SHARE (Directory.Claim), so a fold that runs at the same time waits for this commit, and a comment after the
// fold is refused with 409 CLAIM_FOLDED (E34). The claims row is not updated: comment_count and last_activity_at on
// it are the hot-list job's copies (CI-B-003 (5)); getClaim counts the rows.
func (s *Service) CreateComment(ctx context.Context, tx pgx.Tx, claimID, userID, body string, now time.Time) (oapi.Comment, error) {
	c, err := Directory{}.Claim(ctx, tx, claimID)
	if errors.Is(err, ErrNotFound) {
		return oapi.Comment{}, errNotFound
	}
	if err != nil {
		return oapi.Comment{}, err
	}
	if c.Folded {
		return oapi.Comment{}, errClaimFolded
	}
	row, err := claimdb.New(tx).InsertComment(ctx, claimdb.InsertCommentParams{
		ID: ids.NewULID(), ClaimID: claimID, UserID: userID, Body: body, Now: now,
	})
	if err != nil {
		return oapi.Comment{}, fmt.Errorf("insert comment: %w", err)
	}
	if _, err := s.Out.Write(ctx, tx, outbox.Event{
		Topic: TopicClaim, EventType: "comment.created", Version: 1, AggregateType: "claim", AggregateID: claimID, PartitionKey: claimID,
		Payload: commentCreated{CommentID: row.ID, ClaimID: claimID, UserID: userID},
	}); err != nil {
		return oapi.Comment{}, fmt.Errorf("outbox comment.created: %w", err)
	}
	nick, err := s.Users.Nickname(ctx, tx, userID)
	if err != nil {
		return oapi.Comment{}, fmt.Errorf("author nickname: %w", err)
	}
	return comment(row.ID, row.ClaimID, row.UserID, nick, row.Body, row.CreatedAt), nil
}

// PageQuery is a validated page of a list (conventions §5).
type PageQuery struct {
	Page, PageSize int
}

// CommentList is one page of comments and the number of visible comments.
type CommentList struct {
	Items []oapi.Comment
	Total int64
}

// Comments lists the visible comments of claimID, newest first, for v (FR-CL-3). Evidence is a separate table and a
// separate list (FR-CL-5). A folded claim's comments are shown only to its author, like the claim (404 otherwise).
func (s *Service) Comments(ctx context.Context, v Viewer, claimID string, q PageQuery) (CommentList, error) {
	var res CommentList
	if q.Page < 1 || q.PageSize < 1 || q.PageSize > MaxPageSize || q.Page*q.PageSize > MaxSearchDepth {
		return res, fmt.Errorf("comments: page %d × %d out of range", q.Page, q.PageSize)
	}
	off, lim := int32((q.Page-1)*q.PageSize), int32(q.PageSize) //nolint:gosec // both <= MaxSearchDepth, checked above
	err := s.readTx(ctx, func(tx pgx.Tx) error {
		db := claimdb.New(tx)
		row, err := db.GetClaim(ctx, claimID)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return fmt.Errorf("get claim: %w", err)
		}
		if !visible(v, row.Status, row.CreatorID) {
			return errNotFound
		}
		rows, err := db.ListVisibleComments(ctx, claimdb.ListVisibleCommentsParams{ClaimID: claimID, Off: off, Lim: lim})
		if err != nil {
			return fmt.Errorf("list comments: %w", err)
		}
		if res.Total, err = db.CountVisibleComments(ctx, claimID); err != nil {
			return fmt.Errorf("count comments: %w", err)
		}
		authors := make([]string, 0, len(rows))
		seen := map[string]bool{}
		for _, r := range rows {
			if !seen[r.UserID] {
				seen[r.UserID] = true
				authors = append(authors, r.UserID)
			}
		}
		nicks, err := s.Users.Nicknames(ctx, tx, authors)
		if err != nil {
			return err
		}
		res.Items = make([]oapi.Comment, 0, len(rows))
		for _, r := range rows {
			res.Items = append(res.Items, comment(r.ID, r.ClaimID, r.UserID, nicks[r.UserID], r.Body, r.CreatedAt))
		}
		return nil
	})
	return res, err
}
