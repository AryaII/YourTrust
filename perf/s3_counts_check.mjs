// Checks s3_counts.js without k6: `node perf/s3_counts_check.mjs` (node 22).
import assert from 'node:assert/strict';
import { planVotes, expectedCounts, countsOf, compareCounts } from './s3_counts.js';

const none = { like: false, dislike: false, credibility: null };
const liked = { like: true, dislike: false, credibility: null };
const disliked = { like: false, dislike: true, credibility: 'credible' };

// every voter sends the opposite of what it has, so every vote is a change
const plan = planVotes([none, liked, disliked, liked, none]);
assert.deepEqual(plan.values, ['like', 'dislike', 'like', 'dislike', 'like']);
assert.deepEqual(plan.delta, { like: 3 - 2, dislike: 2 - 1 });

// a first run on a claim nobody voted on: N likes; the repeat turns them all into dislikes
assert.deepEqual(planVotes(Array(50).fill(none)).delta, { like: 50, dislike: 0 });
assert.deepEqual(planVotes(Array(50).fill(liked)).delta, { like: -50, dislike: 50 });
assert.deepEqual(planVotes([]).delta, { like: 0, dislike: 0 });

// a voter whose read failed makes the plan unknown: refuse instead of guessing
assert.throws(() => planVotes([none, null]), /voter 1: no MyVotes/);
assert.throws(() => planVotes([{ dislike: true }]), /voter 0/, 'like is required');
assert.throws(() => planVotes([{ like: false, dislike: 'yes' }]), /voter 0/);
// dislike is optional in MyVotes: absent means false
assert.deepEqual(planVotes([{ like: true }, { like: false }]).values, ['dislike', 'like']);

assert.deepEqual(expectedCounts({ like: 3, dislike: 0 }, { like: -2, dislike: 2 }), { like: 1, dislike: 2 });

assert.deepEqual(countsOf({ like_count: 4, dislike_count: 1, credible_count: 9 }), { like: 4, dislike: 1 });
assert.equal(countsOf(undefined), null, 'no stats: the reader has no credibility vote');
assert.equal(countsOf({ like_count: 4 }), null);

const before = { like: 3, dislike: 0 };
const exp = { like: 53, dislike: 0 };
const good = compareCounts(before, exp, { like: 53, dislike: 0 }, 0);
assert.equal(good.ok, true);
assert.equal(good.text, 's3_hot_vote counts: before like 3 dislike 0; expected like 53 dislike 0; after like 53 dislike 0: ✓ (settled after 0 s)');
const lost = compareCounts(before, exp, { like: 52, dislike: 0 }, 70);
assert.equal(lost.ok, false, 'one vote lost');
assert.match(lost.text, /after like 52 dislike 0: ✗ \(not settled after 70 s\)/);
assert.equal(compareCounts(before, exp, { like: 53, dislike: 1 }, 70).ok, false, 'one count too many');
assert.equal(compareCounts(before, exp, null, 70).ok, false);
assert.match(compareCounts(before, exp, null, 70).text, /after unreadable/);

console.log('s3_counts_check: all checks passed');
