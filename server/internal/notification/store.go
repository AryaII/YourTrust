package notification

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/AryaII/yourtrust/server/internal/notification/notificationdb"
	"github.com/AryaII/yourtrust/server/internal/platform/ids"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// Stored payload keys that are served as Notification's top-level fields; every other key is Notification.payload.
const (
	keyTitle = "title"
	keyBody  = "body"
	keyLink  = "link"
)

// insert writes one note: payload = its facts plus title, body and link (CI-C-016 (4), no migration).
func insert(ctx context.Context, q *notificationdb.Queries, n note, now time.Time) error {
	p := make(map[string]any, len(n.Facts)+3)
	for k, v := range n.Facts {
		p[k] = v
	}
	p[keyTitle], p[keyBody] = n.Title, n.Body
	if n.Link != nil {
		p[keyLink] = n.Link
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("notification payload: %w", err)
	}
	if err := q.InsertNotification(ctx, notificationdb.InsertNotificationParams{
		ID: ids.NewULID(), UserID: n.UserID, Type: n.Type, Payload: raw, Now: now,
	}); err != nil {
		return fmt.Errorf("insert notification: %w", err)
	}
	return nil
}

// toAPI splits a stored row into Notification: title, body and link out of the payload, the rest stays payload. A
// payload that is not an object (never written by this module) is served as an empty one.
func toAPI(id, typ string, raw []byte, readAt *time.Time, createdAt time.Time) oapi.Notification {
	n := oapi.Notification{Id: id, Type: typ, ReadAt: readAt, CreatedAt: createdAt, Payload: map[string]interface{}{}}
	var p map[string]json.RawMessage
	if json.Unmarshal(raw, &p) != nil {
		return n
	}
	for k, v := range p {
		switch k {
		case keyTitle, keyBody:
			var s string
			if json.Unmarshal(v, &s) == nil {
				if k == keyTitle {
					n.Title = &s
				} else {
					n.Body = &s
				}
			}
		case keyLink:
			var l link
			if json.Unmarshal(v, &l) == nil && l.Kind != "" && ids.ValidULID(l.ID) {
				n.Link = &struct {
					Id   string `json:"id"` //nolint:revive // the generated type's field name, so the types are identical
					Kind string `json:"kind"`
				}{Id: l.ID, Kind: l.Kind}
			}
		default:
			var x any
			if json.Unmarshal(v, &x) == nil {
				n.Payload[k] = x
			}
		}
	}
	return n
}
