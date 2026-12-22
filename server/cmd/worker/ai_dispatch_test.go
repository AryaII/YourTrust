package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/AryaII/yourtrust/server/internal/platform/clock"
	"github.com/AryaII/yourtrust/server/internal/platform/kafka"
)

// Unit cases that never reach the database (Pool is nil: touching it would panic).

const evID = `"event_id":"0b1c3c58-62c4-4a7e-9a52-0d6c8f4d2b11","event_version":1`

func TestFR_BT_5_DispatchIgnoresOtherBountyEvents(t *testing.T) {
	d := &aiDispatcher{Clock: clock.Real{}}
	for name, v := range map[string]string{
		"taken":          `{` + evID + `,"event_type":"bounty.taken","payload":{}}`,
		"status_changed": `{` + evID + `,"event_type":"bounty.status_changed","payload":{}}`,
		"arbitration":    `{` + evID + `,"event_type":"arbitration.opened","payload":{}}`,
		"published human": `{` + evID + `,"event_type":"bounty.published","payload":{"bounty_id":"01JFQ0000000000000000000AA",` +
			`"claim_id":"01JFQ0000000000000000000AB","poster_id":"01JFQ0000000000000000000AC","reward":100,"mode":"human",` +
			`"deadline":"2026-12-30T00:00:00Z","compensation_hold":20}}`,
	} {
		assert.NoError(t, d.Handle(context.Background(), kafka.Record{Value: []byte(v)}), name)
	}
}

func TestFR_BT_5_DispatchMalformedMessageIsPermanent(t *testing.T) {
	d := &aiDispatcher{Clock: clock.Real{}}
	sub := `{` + evID + `,"event_type":"bounty.submitted"`
	pub := `{` + evID + `,"event_type":"bounty.published"`
	for name, v := range map[string]string{
		"null":              `null`,
		"not json":          `{"event_id":`,
		"no event_id":       `{"event_type":"bounty.submitted","payload":{}}`,
		"payload string":    sub + `,"payload":"x"}`,
		"bad ulid":          sub + `,"payload":{"bounty_id":"x","submission_id":"01JFQ0000000000000000000AA","seq":1}}`,
		"seq 0":             sub + `,"payload":{"bounty_id":"01JFQ0000000000000000000AA","submission_id":"01JFQ0000000000000000000AB","seq":0}}`,
		"seq 4":             sub + `,"payload":{"bounty_id":"01JFQ0000000000000000000AA","submission_id":"01JFQ0000000000000000000AB","seq":4}}`,
		"published no id":   pub + `,"payload":{"mode":"ai"}}`,
		"published mode":    pub + `,"payload":{"bounty_id":"01JFQ0000000000000000000AA","mode":"robot"}}`,
		"published payload": pub + `,"payload":[1]}`,
		"version 2": `{"event_id":"0b1c3c58-62c4-4a7e-9a52-0d6c8f4d2b11","event_version":2,"event_type":"bounty.submitted",` +
			`"payload":{"bounty_id":"01JFQ0000000000000000000AA","submission_id":"01JFQ0000000000000000000AB","seq":1}}`,
	} {
		err := d.Handle(context.Background(), kafka.Record{Value: []byte(v)})
		assert.True(t, kafka.IsPermanent(err), "%s: %v", name, err)
	}
}
