import { Alert, Button, Segmented, Space, Spin, Typography, theme } from 'antd';
import { useQuery } from '@tanstack/react-query';
import { useRef, useState } from 'react';
import { Link, useSearchParams } from 'react-router-dom';
import { api } from '../api/client';
import { newIdempotencyKey, unwrap } from '../api/query';
import type { components } from '../api/schema';
import { useSession } from '../auth/useSession';
import { QueryError, RefetchError } from '../components/QueryError';
import { DECISION_LABEL } from '../components/claim/ReviewRecord';
import { DissentRequest } from '../components/review/DissentRequest';
import { ReviewTaskView } from '../components/review/ReviewTaskView';
import { DOMAIN_LABEL, verdictText } from '../lib/claimLabels';
import { pageParam } from '../lib/claimRules';
import { ReviewDrafts, assignedKey, type ReviewDecision } from '../lib/reviewRules';

type ReviewTask = components['schemas']['ReviewTask'];
type Tab = 'open' | 'closed';

const PAGE_SIZE = 20;

/** What the page says after a vote: the task leaves the open list, so the page keeps the note. */
interface Voted {
  owner: string | null;
  title: string;
  claimId: string;
  decision: ReviewDecision;
}

function Pager({ page, hasMore, onPage }: { page: number; hasMore: boolean; onPage: (p: number) => void }) {
  if (page <= 1 && !hasMore) return null;
  return (
    <Space style={{ marginTop: 8 }}>
      <Button disabled={page <= 1} onClick={() => onPage(page - 1)}>
        上一页
      </Button>
      <Typography.Text type="secondary">第 {page} 页</Typography.Text>
      <Button disabled={!hasMore} onClick={() => onPage(page + 1)}>
        下一页
      </Button>
    </Space>
  );
}

/** A 403, 404 or 409 to a vote: kept by the page, since the re-read list may no longer hold the task. */
interface Refused {
  owner: string | null;
  title: string;
  text: string;
}

/** One open task in the selector above the workspace: the claim title, and its deadline. */
function TaskPick({ t, on, onPick }: { t: ReviewTask; on: boolean; onPick: () => void }) {
  return (
    <Button
      type={on ? 'primary' : 'default'}
      aria-pressed={on}
      onClick={onPick}
      data-testid="review-task-pick"
      style={{ height: 'auto', padding: '6px 12px', textAlign: 'left', whiteSpace: 'normal', maxWidth: 360 }}
    >
      {t.claim.title}
    </Button>
  );
}

/**
 * One row of 最近结束: the claim (a link to its 评审记录), my decision, the claim's state today, and the dissent
 * request or the link to its case (FR-RV-8).
 */
function ClosedRow({ t }: { t: ReviewTask }) {
  const { token } = theme.useToken();
  return (
    <article
      data-testid="review-closed"
      style={{
        padding: '12px 0',
        borderBottom: `1px solid ${token.colorBorderSecondary}`,
        display: 'flex',
        flexDirection: 'column',
        gap: 4,
      }}
    >
      <Link to={`/claims/${t.claim.id}`}>
        <Typography.Text strong>{t.claim.title}</Typography.Text>
      </Link>
      <Typography.Text>
        {`你的结论：${t.my_decision ? DECISION_LABEL[t.my_decision] : '未投票'} · 说法现在：${verdictText(t.claim)}`}
      </Typography.Text>
      <Typography.Text type="secondary">
        {`${DOMAIN_LABEL[t.claim.domain] ?? t.claim.domain} · 全部理由已公开在说法页的「评审记录」里`}
      </Typography.Text>
      {t.arbitration_id ? (
        <Link to={`/arbitrations/${t.arbitration_id}`} data-testid="review-arbitration-link">
          查看异议仲裁
        </Link>
      ) : (
        <DissentRequest
          claimId={t.claim.id}
          offered={t.can_request_arbitration}
          dissentUntil={t.dissent_until}
        />
      )}
    </article>
  );
}

/**
 * Route `/reviews`, 我的评审 (login only): the reviewer's workspace, laid out as the prototype `Review.dc.html`
 * (FR-RV-1, FR-RV-2; CI-B-018 (3)). Two views, kept in the address with the page (`?tab=closed`, `?page=`):
 * - 待评审 (default): `listAssignedReviews` with `status=open`, oldest first as the server lists them. The open tasks
 *   are buttons above the workspace (`?task=` picks one; the first by default) and the picked one is shown by
 *   `ReviewTaskView`. None → 「现在没有待你投票的评审。」 After a vote the page says what was submitted, and that
 *   the result and every signed reason go public on the claim page once the panel closes; the next task is shown.
 * - 最近结束: `status=closed`, the panels I voted on that closed in the last 7 days, each with my decision and a link
 *   to the claim's 评审记录.
 *
 * - 申请异议仲裁 (FR-RV-8): a closed row with `can_request_arbitration` carries `DissentRequest` (the lone reviewer
 *   of a 2:1 panel, until `dissent_until`); a row with `arbitration_id` links to the case instead.
 */
export default function ReviewsPage() {
  const [params, setParams] = useSearchParams();
  const { user } = useSession();
  const owner = user?.id ?? null;
  const tab: Tab = params.get('tab') === 'closed' ? 'closed' : 'open';
  const page = pageParam(params.get('page'));
  const [voted, setVoted] = useState<Voted | null>(null);
  const [refused, setRefused] = useState<Refused | null>(null);
  // Drafts and keys of one user's tasks; a sign-out or an account switch starts a new store.
  const store = useRef<{ owner: string | null; drafts: ReviewDrafts } | null>(null);
  if (store.current?.owner !== owner) store.current = { owner, drafts: new ReviewDrafts(newIdempotencyKey) };
  const drafts = store.current.drafts;

  const q = useQuery({
    queryKey: [...assignedKey, tab, page],
    queryFn: () =>
      unwrap(
        api.GET('/api/v1/reviews/assigned', {
          params: { query: { status: tab, page, page_size: PAGE_SIZE } },
        }),
      ),
  });

  const go = (next: { tab?: Tab; page?: number; task?: string }) => {
    const p = new URLSearchParams();
    const t = next.tab ?? tab;
    if (t === 'closed') p.set('tab', 'closed');
    const pg = next.page ?? 1;
    if (pg > 1) p.set('page', String(pg));
    if (next.task) p.set('task', next.task);
    setParams(p);
  };

  // A later page can become empty (its last task was voted on): the pager stays, so the reader can go back.
  const emptyText = (text: string) => (
    <Space direction="vertical">
      <Typography.Text type="secondary">{text}</Typography.Text>
      <Pager page={page} hasMore={false} onPage={(p) => go({ page: p })} />
    </Space>
  );

  let body;
  if (q.isPending) body = <Spin style={{ display: 'block', margin: '48px auto' }} />;
  else if (q.isLoadingError) body = <QueryError error={q.error} onRetry={() => void q.refetch()} />;
  else if (tab === 'closed') {
    body =
      q.data.items.length === 0 ? (
        emptyText(page > 1 ? '这一页没有内容了。' : '最近 7 天没有结束的评审。')
      ) : (
        <div>
          {q.data.items.map((t) => (
            <ClosedRow key={t.id} t={t} />
          ))}
          <Pager page={page} hasMore={q.data.has_more} onPage={(p) => go({ page: p })} />
        </div>
      );
  } else if (q.data.items.length === 0) {
    body = emptyText(page > 1 ? '这一页没有待评审的说法了。' : '现在没有待你投票的评审。');
  } else {
    const items = q.data.items;
    const picked = items.find((t) => t.id === params.get('task')) ?? items[0]!;
    body = (
      <Space direction="vertical" size={18} style={{ width: '100%' }}>
        {items.length > 1 && (
          <div style={{ display: 'flex', flexWrap: 'wrap', gap: 8 }} data-testid="review-task-picker">
            {items.map((t) => (
              <TaskPick key={t.id} t={t} on={t.id === picked.id} onPick={() => go({ page, task: t.id })} />
            ))}
          </div>
        )}
        <Pager page={page} hasMore={q.data.has_more} onPage={(p) => go({ page: p })} />
        {/* A new key per task: the form of one task never carries into the next (drafts are kept per task). */}
        <ReviewTaskView
          key={picked.id}
          task={picked}
          drafts={drafts}
          onVoted={(t, decision) => {
            setRefused(null);
            setVoted({ owner, title: t.claim.title, claimId: t.claim.id, decision });
          }}
          onRefused={(t, text) => {
            setVoted(null);
            setRefused({ owner, title: t.claim.title, text });
          }}
        />
      </Space>
    );
  }

  const note = voted && voted.owner === owner ? voted : null;
  const refusal = refused && refused.owner === owner ? refused : null;
  const total = tab === 'open' && q.data ? (q.data.total ?? null) : null;

  return (
    <Space direction="vertical" size={16} style={{ width: '100%' }}>
      <Typography.Title level={1} style={{ margin: 0, fontSize: 28 }}>
        我的评审
      </Typography.Title>
      <Segmented<Tab>
        value={tab}
        onChange={(t) => go({ tab: t })}
        options={[
          { value: 'open', label: total !== null ? `待评审（${total}）` : '待评审' },
          { value: 'closed', label: '最近结束' },
        ]}
      />
      {note && (
        <Alert
          type="success"
          showIcon
          closable
          onClose={() => setVoted(null)}
          data-testid="review-voted"
          message={`已提交评审：${note.title}，你的结论：${DECISION_LABEL[note.decision]}`}
          description={
            <>
              三票都投完后评审结束，结果和三位评审员的署名理由会公开在
              <Link to={`/claims/${note.claimId}`}>说法页</Link>
              的「评审记录」里。
            </>
          }
        />
      )}
      {refusal && (
        <Alert
          type="error"
          showIcon
          closable
          onClose={() => setRefused(null)}
          data-testid="review-refused"
          role="alert"
          message={`评审没有提交：${refusal.title}`}
          description={refusal.text}
        />
      )}
      {/* CI-C-020: a failed refetch (after a vote) keeps the tasks, with the bar above them. */}
      <RefetchError query={q} />
      {body}
    </Space>
  );
}
