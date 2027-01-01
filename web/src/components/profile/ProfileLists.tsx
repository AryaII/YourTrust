import type { MouseEvent, ReactNode } from 'react';
import { Badge, Button, Space, Spin, Tag, Typography, theme } from 'antd';
import { useQuery } from '@tanstack/react-query';
import { Link, useHref, useNavigate } from 'react-router-dom';
import { api } from '../../api/client';
import { unwrap } from '../../api/query';
import type { components } from '../../api/schema';
import { KIND_LABEL, ROLE_LABEL } from '../../lib/arbitrationRules';
import { verdictText } from '../../lib/claimLabels';
import {
  ARB_ENTRY_OFF,
  ARB_PENDING,
  MY_ARBS_EMPTY,
  MY_CLAIMS_EMPTY,
  MY_PAGE_SIZE as PAGE_SIZE,
  hasMore,
  myArbitrationsKey,
  myClaimsKey,
  type ArbRole,
} from '../../lib/myLists';
import { ARB_STATUS_LABEL, ARB_VIEW } from '../../lib/profileLabels';
import { formatTime } from '../../lib/time';
import { QueryError, RefetchError } from '../QueryError';

type ClaimSummary = components['schemas']['ClaimSummary'];
type ArbRow = components['schemas']['ArbitrationPage']['items'][number];

function card(token: ReturnType<typeof theme.useToken>['token']) {
  return {
    border: `${token.lineWidth}px ${token.lineType} ${token.colorBorder}`,
    borderRadius: token.borderRadiusLG,
    padding: token.padding,
    display: 'flex',
    flexDirection: 'column',
    gap: token.marginXXS,
  } as const;
}

/** A paged list with the profile's heading, empty line and 上一页 / 下一页 (shown only when there is a second page). */
function Paged<T>({
  testId,
  title,
  q,
  empty,
  page,
  onPage,
  row,
}: {
  testId: string;
  title: string;
  q: {
    isPending: boolean;
    isError: boolean;
    isFetching: boolean;
    error: unknown;
    data?: { items: T[]; has_more?: boolean; total?: number | null; page_size?: number };
    refetch: () => unknown;
  };
  empty: string;
  page: number;
  onPage: (page: number) => void;
  row: (item: T) => ReactNode;
}) {
  const { token } = theme.useToken();
  let body: ReactNode;
  if (q.isPending) body = <Spin />;
  // CI-C-020: the box only without data; a failed refetch keeps the rows and shows the bar above them.
  else if (!q.data) body = <QueryError error={q.error} onRetry={() => void q.refetch()} />;
  else if (q.data.items.length === 0 && page === 1)
    body = (
      <Typography.Text type="secondary" data-testid={`${testId}-empty`}>
        {empty}
      </Typography.Text>
    );
  else
    body = (
      <>
        {q.data.items.map(row)}
        {(page > 1 || hasMore(q.data, page)) && (
          <Space>
            <Button disabled={page <= 1} onClick={() => onPage(page - 1)}>
              上一页
            </Button>
            <Typography.Text type="secondary">第 {page} 页</Typography.Text>
            <Button disabled={!hasMore(q.data, page)} onClick={() => onPage(page + 1)}>
              下一页
            </Button>
          </Space>
        )}
      </>
    );
  return (
    <section data-testid={testId} style={{ display: 'flex', flexDirection: 'column', gap: token.marginSM }}>
      <Typography.Title level={2} style={{ margin: 0, fontSize: token.fontSizeLG }}>
        {title}
      </Typography.Title>
      <RefetchError query={q} />
      {body}
    </section>
  );
}

const VERDICT_COLOR: Partial<Record<ClaimSummary['verdict_state'], string>> = {
  provisional: 'gold',
  final: 'green',
  in_review: 'processing',
};

/**
 * 我发起的说法 (`listMyClaims`, CI-B-025 (1)): newest first, folded ones included. A row is the title (link), the state
 * chip (the verdict as on the claim page; 「已折叠」 for a folded one) and 「证据 N 条 · 观点 N 条」.
 */
export function MyClaims({
  userId,
  page,
  onPage,
}: {
  userId: string;
  page: number;
  onPage: (n: number) => void;
}) {
  const { token } = theme.useToken();
  const q = useQuery({
    queryKey: myClaimsKey(userId, page),
    queryFn: () =>
      unwrap(api.GET('/api/v1/me/claims', { params: { query: { page, page_size: PAGE_SIZE } } })),
  });
  return (
    <Paged<ClaimSummary>
      testId="profile-my-claims"
      title="我发起的说法"
      q={q}
      empty={MY_CLAIMS_EMPTY}
      page={page}
      onPage={onPage}
      row={(c) => (
        <article key={c.id} data-testid="profile-claim" style={card(token)}>
          <Link to={`/claims/${c.id}`} style={{ fontWeight: 700 }}>
            {c.title}
          </Link>
          <div>
            {c.status === 'folded' ? (
              <Tag color="orange">已折叠</Tag>
            ) : (
              <Tag color={VERDICT_COLOR[c.verdict_state]}>{verdictText(c)}</Tag>
            )}
            <Typography.Text type="secondary">{`证据 ${c.evidence_count} 条 · 观点 ${c.comment_count} 条`}</Typography.Text>
          </div>
        </article>
      )}
    />
  );
}

/**
 * The caller's arbitration cases (`listMyArbitrations`, CI-B-025 (1)): 我参与的仲裁（当事人） with `role=party`,
 * 我担任仲裁员的案件 with `role=arbitrator`. The server orders the ones with something to do first. A row is the claim
 * title (link to `/arbitrations/{id}`), 「待你处理」 when `pending`, the kind, the state, the caller's role and the
 * deadline of the current step.
 */
export function MyArbitrations({
  userId,
  role,
  page,
  onPage,
}: {
  userId: string;
  role: ArbRole;
  page: number;
  onPage: (n: number) => void;
}) {
  const { token } = theme.useToken();
  const q = useQuery({
    queryKey: myArbitrationsKey(userId, role, page),
    queryFn: () =>
      unwrap(api.GET('/api/v1/arbitrations', { params: { query: { role, page, page_size: PAGE_SIZE } } })),
  });
  return (
    <Paged<ArbRow>
      testId={`profile-arbitrations-${role}`}
      title={role === 'party' ? '我参与的仲裁（当事人）' : '我担任仲裁员的案件'}
      q={q}
      empty={MY_ARBS_EMPTY[role]}
      page={page}
      onPage={onPage}
      row={(a) => (
        <article key={a.id} data-testid="profile-arbitration" style={card(token)}>
          <Link to={`/arbitrations/${a.id}`} style={{ fontWeight: 700 }}>
            {a.title}
          </Link>
          <div>
            {a.pending && <Tag color="red">待你处理</Tag>}
            <Tag>{ARB_STATUS_LABEL[a.status] ?? a.status}</Tag>
            <Typography.Text type="secondary">
              {[
                KIND_LABEL[a.kind as keyof typeof KIND_LABEL] ?? a.kind,
                ROLE_LABEL[a.my_role as keyof typeof ROLE_LABEL] ?? a.my_role,
                a.due_at && a.status !== 'closed' ? `截止 ${formatTime(a.due_at)}` : null,
              ]
                .filter(Boolean)
                .join(' · ')}
            </Typography.Text>
          </div>
        </article>
      )}
    />
  );
}

/**
 * 「仲裁」 in the profile header (FR-AC-7), state from `useArbitrationEntry`: for an assigned arbitrator a real link to
 * 我担任仲裁员的案件 (`?tab=arb`; a plain click stays in the app) with the red dot and a hidden 「有待处理的仲裁」;
 * otherwise a greyed entry titled 「没有被指派给你的仲裁案件」, as the prototype draws it.
 */
export function ArbitrationEntry({
  userId,
  assigned,
  dot,
}: {
  userId: string;
  assigned: boolean;
  dot: boolean;
}) {
  const { token } = theme.useToken();
  const navigate = useNavigate();
  const to = `/users/${userId}?tab=${ARB_VIEW}`;
  const href = useHref(to);
  // Not `disabled`: a disabled button takes no focus and no hover, so keyboard, touch and screen-reader users would
  // never get the reason (review finding 2). It stays focusable, says aria-disabled, does nothing on a press and
  // carries the reason as its description.
  if (!assigned)
    return (
      <>
        <Button
          size="large"
          aria-disabled="true"
          aria-describedby="arb-entry-off"
          title={ARB_ENTRY_OFF}
          onClick={(e) => e.preventDefault()}
          autoInsertSpace={false}
          data-testid="profile-arbitration-entry"
          style={{
            fontWeight: token.fontWeightStrong,
            color: token.colorTextDisabled,
            background: token.colorBgContainerDisabled,
            borderColor: token.colorBorder,
            cursor: 'not-allowed',
          }}
        >
          仲裁
        </Button>
        <span id="arb-entry-off" style={{ position: 'absolute', left: -9999 }}>
          {ARB_ENTRY_OFF}
        </span>
      </>
    );
  const onClick = (e: MouseEvent<HTMLElement>) => {
    if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    navigate(to);
  };
  return (
    <Badge dot={dot} offset={[-4, 4]}>
      <Button
        size="large"
        href={href}
        onClick={onClick}
        autoInsertSpace={false}
        data-testid="profile-arbitration-entry"
        style={{ fontWeight: token.fontWeightStrong }}
      >
        仲裁
        {dot && (
          <span data-testid="arbitration-dot" style={{ position: 'absolute', left: -9999 }}>
            {ARB_PENDING}
          </span>
        )}
      </Button>
    </Badge>
  );
}
