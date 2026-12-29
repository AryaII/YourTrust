// NFR-PERF S3: what the votes of s3_hot_vote must do to the claim's like and dislike counts (CI-O-009 (2)). No k6
// import, so `node perf/s3_counts_check.mjs` checks it without k6.
//
// k6 VUs share no memory, so the script decides in setup() what every VU will send: setup reads each voter's own
// vote (MyVotes) and gives the VU the opposite like value (dislike after a like, like after a dislike or no vote);
// every vote is therefore a real change, also on a repeated run, and the effect of all of them on the counts is known
// before any is sent. teardown() reads the counts again and compares.

// planVotes turns the voters' MyVotes (null when the read failed) into the value each one sends and the change
// those values make to like_count and dislike_count when every vote succeeds.
export function planVotes(mine) {
  const values = [];
  const delta = { like: 0, dislike: 0 };
  mine.forEach((m, i) => {
    // MyVotes requires like; dislike is optional in the contract (CI-O-002): absent means false
    if (!m || typeof m.like !== 'boolean' || (m.dislike !== undefined && typeof m.dislike !== 'boolean')) {
      throw new Error(`voter ${i}: no MyVotes (the read before the run failed), so what it sends is unknown`);
    }
    if (m.like) { // like -> dislike
      values.push('dislike');
      delta.like -= 1;
      delta.dislike += 1;
    } else if (m.dislike) { // dislike -> like
      values.push('like');
      delta.dislike -= 1;
      delta.like += 1;
    } else { // none -> like
      values.push('like');
      delta.like += 1;
    }
  });
  return { values, delta };
}

// expectedCounts is before plus delta.
export function expectedCounts(before, delta) {
  return { like: before.like + delta.like, dislike: before.dislike + delta.dislike };
}

// countsOf reads {like, dislike} from a ClaimStats (null when absent: the reader has no credibility vote).
export function countsOf(stats) {
  if (!stats || !Number.isInteger(stats.like_count) || !Number.isInteger(stats.dislike_count)) return null;
  return { like: stats.like_count, dislike: stats.dislike_count };
}

// compareCounts gives the verdict line printed at the end of the run.
export function compareCounts(before, expected, after, settledS) {
  const show = (c) => (c ? `like ${c.like} dislike ${c.dislike}` : 'unreadable');
  const ok = !!after && after.like === expected.like && after.dislike === expected.dislike;
  const tail = ok ? `settled after ${settledS} s` : `not settled after ${settledS} s`;
  return {
    ok,
    text: `s3_hot_vote counts: before ${show(before)}; expected ${show(expected)}; after ${show(after)}: ${ok ? '✓' : '✗'} (${tail})`,
  };
}
