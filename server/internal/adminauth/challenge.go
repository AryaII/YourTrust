package adminauth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/AryaII/yourtrust/server/internal/platform/ns"
)

// The sign-in challenge between the password and the code (CI-A-035 (2)): a random id that names, in Redis, the
// admin who passed step 1 and the trusted device step 1 found (if any). It lives challengeTTL and ends after
// maxWrongCodes wrong codes, or when a sign-in with it succeeds. Redis holds nothing that moves points or state: a
// lost challenge only means the admin types the password again. Without Redis there is no sign-in (503).
//
// Attempts are counted when they start (attempt), before the code is checked, as the login lock counts: otherwise 50
// parallel guesses would all pass the "not ended yet" check. So at most maxWrongCodes codes are ever checked per
// challenge, a correct code answered 403 UNTRUSTED_DEVICE included.
const (
	challengeTTL  = 5 * time.Minute
	maxWrongCodes = 5
)

// challenge is what step 2 needs from step 1. Only ids: never the password, the device token or its hash.
type challenge struct {
	userID   string
	deviceID string // the live trusted device step 1 found; "" when the device was not trusted
	attempt  int64  // this attempt's number (1 … maxWrongCodes)
}

var errNoChallenge = errors.New("challenge unknown, expired or ended")

type challenges struct {
	redis *goredis.Client
	ns    ns.NS
}

func (c *challenges) key(id string) string { return c.ns.RedisKey("adminauth", "challenge", id) }

// newID is 32 random bytes in URL-safe base64 (43 characters): not guessable within its 5 minutes.
func newID() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", errors.New("challenge: no random id")
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// create stores ch and returns its id.
func (c *challenges) create(ctx context.Context, ch challenge) (string, error) {
	if c.redis == nil {
		return "", errRevocationUnavailable
	}
	id, err := newID()
	if err != nil {
		return "", err
	}
	k := c.key(id)
	_, err = c.redis.TxPipelined(ctx, func(p goredis.Pipeliner) error {
		p.HSet(ctx, k, "u", ch.userID, "d", ch.deviceID, "n", 0)
		p.Expire(ctx, k, challengeTTL)
		return nil
	})
	if err != nil {
		return "", errors.Join(errRevocationUnavailable, err)
	}
	return id, nil
}

// attemptScript counts one attempt and returns {user, device, n}; nothing for a challenge that is gone or used up.
// It never creates a key (a bare HINCRBY on an expired challenge would recreate it without a TTL).
var attemptScript = goredis.NewScript(`
if redis.call('EXISTS', KEYS[1]) == 0 then return false end
local n = redis.call('HINCRBY', KEYS[1], 'n', 1)
if n > tonumber(ARGV[1]) then redis.call('DEL', KEYS[1]) return false end
local v = redis.call('HMGET', KEYS[1], 'u', 'd')
return {v[1], v[2] or '', n}`)

// attempt starts one code check on challenge id: errNoChallenge when it is unknown, expired or ended.
func (c *challenges) attempt(ctx context.Context, id string) (challenge, error) {
	if c.redis == nil {
		return challenge{}, errRevocationUnavailable
	}
	if id == "" || len(id) > 64 {
		return challenge{}, errNoChallenge
	}
	v, err := attemptScript.Run(ctx, c.redis, []string{c.key(id)}, maxWrongCodes).Slice()
	if errors.Is(err, goredis.Nil) {
		return challenge{}, errNoChallenge
	}
	if err != nil {
		return challenge{}, errors.Join(errRevocationUnavailable, err)
	}
	if len(v) != 3 {
		return challenge{}, errNoChallenge
	}
	u, _ := v[0].(string)
	d, _ := v[1].(string)
	n, _ := v[2].(int64)
	if u == "" {
		return challenge{}, errNoChallenge
	}
	return challenge{userID: u, deviceID: d, attempt: n}, nil
}

// end deletes the challenge: a successful sign-in, the last allowed wrong code, or an account that may no longer
// sign in.
func (c *challenges) end(ctx context.Context, id string) error {
	return c.redis.Del(ctx, c.key(id)).Err()
}
