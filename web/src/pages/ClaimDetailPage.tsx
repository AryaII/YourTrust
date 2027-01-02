import {
  Alert,
  Button,
  Col,
  Empty,
  Result,
  Row,
  Space,
  Spin,
  Tabs,
  Tag,
  Typography,
  theme as antTheme,
} from 'antd';
import { useInfiniteQuery, useQuery, useQueryClient } from '@tanstack/react-query';
import { useEffect, useRef, useState, type ReactNode } from 'react';
import { Link, useParams } from 'react-router-dom';
import { api } from '../api/client';
import type { components } from '../api/schema';
import { asUiError, unwrap } from '../api/query';
import { useSession } from '../auth/useSession';
import { ExternalLink, MaterialLinks } from '../components/ExternalLink';
import { FavouriteButton } from '../components/FavouriteButton';
import { QueryError, RefetchError } from '../components/QueryError';
import { AiSummaryCard } from '../components/claim/AiSummaryCard';
import { useAiSummary } from '../components/claim/useAiSummary';
import { BountyCard } from '../components/claim/BountyCard';
import { CommentForm } from '../components/claim/CommentForm';
import { EvidenceForm } from '../components/claim/EvidenceForm';
import { ReviewRecord } from '../components/claim/ReviewRecord';
import { DissentRequest } from '../components/review/DissentRequest';
import { ReportLink } from '../components/moderation/ReportLink';
import { TipBox } from '../components/claim/TipBox';
import { VotePanel } from '../components/claim/VotePanel';
import { DOMAIN_LABEL, verdictText } from '../lib/claimLabels';
import { evidenceAnchor, numbersByEvidence } from '../lib/summaryRefs';
import { formatTime } from '../lib/time';

type ClaimDetail = components['schemas']['ClaimDetail'];
type ClaimSummary = components['schemas']['ClaimSummary'];
type Evidence = components['schemas']['Evidence'];
type Comment = components['schemas']['Comment'];

const PAGE_SIZE = 20;

/** The prototype's amber 「暂定」 badge; a final verdict in the primary colour. */
const VERDICT_COLOR: Partial<Record<ClaimSummary['verdict_state'], string>> = {
  provisional: 'gold',
  final: 'blue',
  in_review: 'processing',
};

/** How long an evidence item stays marked after a reference in the AI summary scrolled to it. */
const MARK_MS = 2000;
/** A reference loads further evidence pages until its item is there, up to this many pages in all (200 items). */
const MAX_REF_PAGES = 10;

/**
 * One item of the evidence or opinion list, as the prototype's `<article>`: a line under each, no card. An
 * evidence item has a DOM id (the target of the summary's references) and can be marked briefly.
 */
function Item({
  testId,
  anchor,
  marked = false,
  children,
}: {
  testId: string;
  anchor?: string;
  marked?: boolean;
  children: ReactNode;
}) {
  const { token } = antTheme.useToken();
  return (
    <article
      id={anchor}
      // Focusable by script only, so a keyboard user lands on the item a reference points to.
      tabIndex={anchor === undefined ? undefined : -1}
      data-testid={testId}
      data-marked={marked ? 'true' : undefined}
      style={{
        outline: 'none',
        borderBottom: `1px solid ${token.colorBorderSecondary}`,
        paddingBottom: 14,
        display: 'flex',
        flexDirection: 'column',
        gap: 6,
        background: marked ? token.colorWarningBg : undefined,
        transition: 'background-color 0.6s',
      }}
    >
      {children}
    </article>
  );
}

/** The numbers 「[1]」「[3]」 that the AI summary uses for this evidence item (CI-C-008 (9)). */
function RefNumbers({ numbers }: { numbers: number[] }) {
  if (numbers.length === 0) return null;
  return (
    <Typography.Text strong data-testid="evidence-ref">
      {numbers.map((n) => `[${n}]`).join('')}
    </Typography.Text>
  );
}

function EvidenceItem({
  e,
  claimId,
  numbers,
  marked,
  canReport,
}: {
  e: Evidence;
  claimId: string;
  numbers: number[];
  marked: boolean;
  /** FR-MD-1: the item is not the reader's own. */
  canReport: boolean;
}) {
  const anchor = evidenceAnchor(e.id);
  if (e.status === 'folded') {
    return (
      <Item testId="evidence" anchor={anchor} marked={marked}>
        <Space wrap size={8}>
          <RefNumbers numbers={numbers} />
          <Typography.Text type="secondary">该证据已折叠</Typography.Text>
        </Space>
      </Item>
    );
  }
  return (
    <Item testId="evidence" anchor={anchor} marked={marked}>
      <Space wrap size={8}>
        <RefNumbers numbers={numbers} />
        <Link to={`/users/${e.author.id}`}>
          <Typography.Text strong>{e.author.nickname}</Typography.Text>
        </Link>
        <Tag color={e.stance === 'support' ? 'green' : 'red'}>{e.stance === 'support' ? '支持' : '反驳'}</Tag>
        <Typography.Text type="secondary">{formatTime(e.created_at)}</Typography.Text>
      </Space>
      <Typography.Paragraph style={{ whiteSpace: 'pre-wrap', marginBottom: 0 }}>
        {e.body}
      </Typography.Paragraph>
      {e.source_url && (
        <Typography.Text>
          来源：
          <ExternalLink url={e.source_url} />
        </Typography.Text>
      )}
      <MaterialLinks materials={e.materials} />
      <div style={{ display: 'flex', alignItems: 'flex-start', gap: 8 }}>
        <div style={{ flex: 1, minWidth: 0 }}>
          <TipBox claimId={claimId} evidence={e} />
        </div>
        <ReportLink type="evidence" id={e.id} text={e.body} shown={canReport} />
      </div>
    </Item>
  );
}

function CommentItem({ c, canReport }: { c: Comment; canReport: boolean }) {
  return (
    <Item testId="comment">
      <Space wrap size={8}>
        <Link to={`/users/${c.user.id}`}>
          <Typography.Text strong>{c.user.nickname}</Typography.Text>
        </Link>
        <Typography.Text type="secondary">观点，不计入定论 · {formatTime(c.created_at)}</Typography.Text>
        <ReportLink type="comment" id={c.id} text={c.body} shown={canReport} />
      </Space>
      <Typography.Paragraph style={{ whiteSpace: 'pre-wrap', marginBottom: 0 }}>
        {c.body}
      </Typography.Paragraph>
    </Item>
  );
}

/** A paged list (evidence or comments) with 「加载更多」. */
function usePaged<T>(key: string, claimId: string, fetchPage: (page: number) => Promise<PageOf<T>>) {
  return useInfiniteQuery({
    queryKey: ['claims', claimId, key],
    queryFn: ({ pageParam }) => fetchPage(pageParam),
    initialPageParam: 1,
    getNextPageParam: (last) => (last.has_more ? last.page + 1 : undefined),
  });
}

interface PageOf<T> {
  items: T[];
  page: number;
  has_more: boolean;
}

function PagedSection<T extends { id: string }>({
  testId,
  query,
  empty,
  render,
  form,
}: {
  testId: string;
  query: ReturnType<typeof usePaged<T>>;
  empty: string;
  render: (item: T) => JSX.Element;
  /** The section's write form (evidence or comment), below the list as in the prototype. */
  form?: JSX.Element;
}) {
  const items = query.data?.pages.flatMap((p) => p.items) ?? [];
  return (
    <div data-testid={testId} style={{ display: 'flex', flexDirection: 'column', gap: 18 }}>
      {query.isPending ? (
        <Spin />
      ) : query.isLoadingError ? (
        <QueryError error={query.error} onRetry={() => void query.refetch()} />
      ) : (
        <>
          {/* CI-C-020: a failed later read (加载更多, the refetch after a write) keeps the items, bar above them. */}
          <RefetchError
            query={query}
            onRetry={query.isFetchNextPageError ? () => void query.fetchNextPage() : undefined}
          />
          {items.length === 0 && <Empty description={empty} />}
          {items.map((it) => (
            <div key={it.id}>{render(it)}</div>
          ))}
          {query.hasNextPage && (
            <div>
              <Button loading={query.isFetchingNextPage} onClick={() => void query.fetchNextPage()}>
                加载更多
              </Button>
            </div>
          )}
        </>
      )}
      {form}
    </div>
  );
}

/**
 * 「投票后显示 AI 总结和投票统计」 above the lists (the prototype's place for it), for a reader who could vote
 * credibility and has not: a guest, or a signed-in user other than the creator whom the server lets vote.
 */
function voteHintShown(d: ClaimDetail, status: string, userId: string | undefined): boolean {
  if (d.stats || d.my_votes?.credibility) return false;
  if (status === 'guest') return true;
  return status === 'user' && userId !== d.creator.id && (d.allowed_actions ?? []).includes('vote');
}

/**
 * Route `/claims/:claimId` (FR-CL-3), laid out as the owner's prototype `docs/prototype/Claim.dc.html`: a title
 * band (domain and linked pages, the title, the verdict), then two columns. The main column has the AI summary
 * (after a credibility vote, FR-PL-3) or the hint that voting shows it, and the tabs 「事实证据」 and 「观点」
 * (evidence and comments, two separate lists with separate counts, spec 13.2), each with its write form below the
 * list. The side column has the votes and the statistics (VotePanel), the bounty box and, once a review panel has
 * closed, 评审记录 (ReviewRecord, FR-RV-2), with 申请异议仲裁 above it when `allowed_actions` has
 * `request_review_arbitration` (DissentRequest, FR-RV-8). The statistics show only
 * once the caller has voted credibility, or for the claim's creator (CI-B-004 (7)); the page shows `stats`
 * whenever the server sends them. Guests can read it (FR-AC-8). A folded claim answers 404 to everyone but its
 * author (CI-B-004 (3)). What the prototype shows and the contract lacks is not built (CI-C-008).
 */
export default function ClaimDetailPage() {
  const { claimId = '' } = useParams();
  const path = { params: { path: { claim_id: claimId } } };
  const { status, user } = useSession();
  const { token } = antTheme.useToken();
  const [tab, setTab] = useState('evidence');
  const qc = useQueryClient();

  const detail = useQuery({
    queryKey: ['claims', claimId, 'detail'],
    queryFn: () => unwrap(api.GET('/api/v1/claims/{claim_id}', path)),
  });
  const evidences = usePaged<Evidence>('evidences', claimId, (page) =>
    unwrap(
      api.GET('/api/v1/claims/{claim_id}/evidences', {
        params: { path: { claim_id: claimId }, query: { page, page_size: PAGE_SIZE } },
      }),
    ),
  );
  const comments = usePaged<Comment>('comments', claimId, (page) =>
    unwrap(
      api.GET('/api/v1/claims/{claim_id}/comments', {
        params: { path: { claim_id: claimId }, query: { page, page_size: PAGE_SIZE } },
      }),
    ),
  );

  const summary = useAiSummary(claimId, detail.data);
  const refNumbers = numbersByEvidence(summary.voted ? summary.q.data?.references : undefined);

  // A reference in the summary: open the evidence tab, load pages until the item is there (at most
  // MAX_REF_PAGES pages in all), scroll to it, focus it and mark it for MARK_MS. A page that failed before the click
  // is asked for again; when a page this click asked for fails (after the client's own retry), the click is given
  // up and the list shows the error as usual. An item that is in no page (deleted since) is given up without a
  // message. Leaving the evidence tab drops the pending click, so the page never jumps later.
  const [target, setTarget] = useState<{ id: string } | null>(null);
  /** The click that asked for the last page, so its own failure ends it. */
  const fetchedFor = useRef<{ id: string } | null>(null);
  const [marked, setMarked] = useState<string | null>(null);
  const markTimer = useRef<ReturnType<typeof setTimeout>>();
  useEffect(() => () => clearTimeout(markTimer.current), []);
  const { isFetching, hasNextPage, isFetchNextPageError, fetchNextPage } = evidences;
  const pagesLoaded = evidences.data?.pages.length ?? 0;
  useEffect(() => {
    if (target === null || tab !== 'evidence') return;
    const el = document.getElementById(evidenceAnchor(target.id));
    if (el) {
      el.scrollIntoView?.({ behavior: 'smooth', block: 'center' });
      el.focus({ preventScroll: true });
      setMarked(target.id);
      clearTimeout(markTimer.current);
      markTimer.current = setTimeout(() => setMarked(null), MARK_MS);
      setTarget(null);
    } else if (isFetching) {
      // Wait for the page being loaded; this runs again when it is there.
    } else if (
      hasNextPage &&
      pagesLoaded < MAX_REF_PAGES &&
      (!isFetchNextPageError || fetchedFor.current !== target)
    ) {
      fetchedFor.current = target;
      void fetchNextPage();
    } else {
      setTarget(null);
    }
  }, [target, tab, pagesLoaded, isFetching, hasNextPage, isFetchNextPageError, fetchNextPage]);
  const openReference = (id: string) => {
    setTab('evidence');
    setTarget({ id });
  };
  const changeTab = (key: string) => {
    setTab(key);
    if (key !== 'evidence') setTarget(null);
  };

  if (detail.isPending) return <Spin />;
  if (detail.isError && asUiError(detail.error).code === 'NOT_FOUND') {
    return <Result status="404" title="说法不存在" subTitle="它可能已被删除或折叠" />;
  }
  // CI-C-020: the whole-page box only when there is nothing to show; otherwise the bar above the title.
  if (detail.isLoadingError) {
    return <QueryError error={detail.error} onRetry={() => void detail.refetch()} />;
  }

  const d = detail.data;
  const c = d.claim;
  const allowed = d.allowed_actions ?? [];
  // FR-MD-1: `report` in `allowed_actions` is the claim's; an evidence item or an opinion can be reported by any
  // signed-in reader but its author (the contract ties `report` to the claim only, CI-C-021 (9)).
  const canReport = (authorId: string) => authorId !== user?.id;
  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 24 }}>
      <RefetchError query={detail} />
      {c.status === 'folded' && (
        <Alert type="warning" showIcon message="该说法已折叠，只有你和管理员能看到" data-testid="folded" />
      )}
      <div
        data-testid="claim-header"
        style={{
          paddingBottom: 20,
          borderBottom: `1px solid ${token.colorBorder}`,
          display: 'flex',
          flexDirection: 'column',
          gap: 8,
        }}
      >
        <Typography.Text type="secondary">
          {DOMAIN_LABEL[c.domain] ?? c.domain}
          {d.sources_count !== undefined && ` · 关联网页 ${d.sources_count} 个`}
          {' · 发起人 '}
          <Link to={`/users/${d.creator.id}`}>{d.creator.nickname}</Link>
          {` · ${formatTime(c.created_at)}`}
        </Typography.Text>
        <Typography.Title level={1} style={{ margin: 0, fontSize: 30 }}>
          {c.title}
        </Typography.Title>
        <div style={{ display: 'flex', alignItems: 'center', gap: 16, flexWrap: 'wrap' }}>
          <Tag color={VERDICT_COLOR[c.verdict_state]} style={{ fontWeight: 700, padding: '2px 12px' }}>
            {verdictText(c)}
          </Tag>
          <span style={{ flex: 1 }} />
          {/* FR-CL-7: right of the verdict, as the prototype draws it. */}
          <FavouriteButton
            key={claimId}
            target="claim"
            targetId={claimId}
            savedId={d.my_favourite_id}
            onChanged={() => void qc.invalidateQueries({ queryKey: ['claims', claimId, 'detail'] })}
          />
          {/* FR-MD-1: 「举报这条说法」 beside 收藏, as `Claim.dc.html` draws it. */}
          <ReportLink
            type="claim"
            id={claimId}
            text={c.title}
            label="举报这条说法"
            strong
            shown={allowed.includes('report')}
          />
        </div>
      </div>
      <Row gutter={[40, 24]} wrap>
        <Col flex="1 1 480px" style={{ minWidth: 0 }}>
          <div style={{ display: 'flex', flexDirection: 'column', gap: 18 }}>
            {voteHintShown(d, status, user?.id) && (
              <Typography.Text type="secondary" data-testid="vote-hint">
                投票后显示 AI 总结和投票统计
              </Typography.Text>
            )}
            <AiSummaryCard summary={summary} onReference={openReference} />
            <Tabs
              activeKey={tab}
              onChange={changeTab}
              items={[
                {
                  key: 'evidence',
                  label: `事实证据 ${c.evidence_count}`,
                  children: (
                    <PagedSection<Evidence>
                      testId="evidence-section"
                      query={evidences}
                      empty="暂无证据"
                      render={(e) => (
                        <EvidenceItem
                          e={e}
                          claimId={claimId}
                          numbers={refNumbers.get(e.id) ?? []}
                          marked={marked === e.id}
                          canReport={canReport(e.author.id)}
                        />
                      )}
                      form={<EvidenceForm claimId={claimId} allowed={allowed.includes('add_evidence')} />}
                    />
                  ),
                },
                {
                  key: 'comments',
                  label: `观点 ${c.comment_count}`,
                  children: (
                    <PagedSection<Comment>
                      testId="comment-section"
                      query={comments}
                      empty="还没有观点"
                      render={(x) => <CommentItem c={x} canReport={canReport(x.user.id)} />}
                      form={<CommentForm claimId={claimId} allowed={allowed.includes('comment')} />}
                    />
                  ),
                },
              ]}
            />
          </div>
        </Col>
        <Col flex="0 1 340px" style={{ minWidth: 0 }}>
          <div style={{ display: 'flex', flexDirection: 'column', gap: 22 }}>
            <VotePanel claimId={claimId} detail={d} />
            <BountyCard
              claimId={claimId}
              bountyIds={d.bounty_ids ?? []}
              canPublish={allowed.includes('create_bounty')}
            />
            {/* FR-RV-8: the button only for the lone reviewer of a 2:1 panel, while the server allows it. */}
            {status === 'user' && (
              <DissentRequest claimId={claimId} offered={allowed.includes('request_review_arbitration')} />
            )}
            <ReviewRecord claimId={claimId} />
          </div>
        </Col>
      </Row>
    </div>
  );
}
