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
import { useInfiniteQuery, useQuery } from '@tanstack/react-query';
import { useState, type ReactNode } from 'react';
import { Link, useParams } from 'react-router-dom';
import { api } from '../api/client';
import type { components } from '../api/schema';
import { asUiError, unwrap } from '../api/query';
import { useSession } from '../auth/useSession';
import { ExternalLink, MaterialLinks } from '../components/ExternalLink';
import { QueryError } from '../components/QueryError';
import { AiSummaryCard } from '../components/claim/AiSummaryCard';
import { BountyCard } from '../components/claim/BountyCard';
import { CommentForm } from '../components/claim/CommentForm';
import { EvidenceForm } from '../components/claim/EvidenceForm';
import { TipBox } from '../components/claim/TipBox';
import { VotePanel } from '../components/claim/VotePanel';
import { DOMAIN_LABEL, verdictText } from '../lib/claimLabels';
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

/** One item of the evidence or opinion list, as the prototype's `<article>`: a line under each, no card. */
function Item({ testId, children }: { testId: string; children: ReactNode }) {
  const { token } = antTheme.useToken();
  return (
    <article
      data-testid={testId}
      style={{
        borderBottom: `1px solid ${token.colorBorderSecondary}`,
        paddingBottom: 14,
        display: 'flex',
        flexDirection: 'column',
        gap: 6,
      }}
    >
      {children}
    </article>
  );
}

function EvidenceItem({ e, claimId }: { e: Evidence; claimId: string }) {
  if (e.status === 'folded') {
    return (
      <Item testId="evidence">
        <Typography.Text type="secondary">该证据已折叠</Typography.Text>
      </Item>
    );
  }
  return (
    <Item testId="evidence">
      <Space wrap size={8}>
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
      <TipBox claimId={claimId} evidence={e} />
    </Item>
  );
}

function CommentItem({ c }: { c: Comment }) {
  return (
    <Item testId="comment">
      <Space wrap size={8}>
        <Link to={`/users/${c.user.id}`}>
          <Typography.Text strong>{c.user.nickname}</Typography.Text>
        </Link>
        <Typography.Text type="secondary">观点，不计入定论 · {formatTime(c.created_at)}</Typography.Text>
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
      ) : query.isError && items.length === 0 ? (
        <QueryError error={query.error} onRetry={() => void query.refetch()} />
      ) : items.length === 0 ? (
        <Empty description={empty} />
      ) : (
        <>
          {items.map((it) => (
            <div key={it.id}>{render(it)}</div>
          ))}
          {query.isError && <QueryError error={query.error} />}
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
 * list. The side column has the votes and the statistics (VotePanel) and the bounty box. The statistics show only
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

  if (detail.isPending) return <Spin />;
  if (detail.isError) {
    if (asUiError(detail.error).code === 'NOT_FOUND') {
      return <Result status="404" title="说法不存在" subTitle="它可能已被删除或折叠" />;
    }
    return <QueryError error={detail.error} onRetry={() => void detail.refetch()} />;
  }

  const d = detail.data;
  const c = d.claim;
  const allowed = d.allowed_actions ?? [];
  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 24 }}>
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
        <Space wrap>
          <Tag color={VERDICT_COLOR[c.verdict_state]} style={{ fontWeight: 700, padding: '2px 12px' }}>
            {verdictText(c)}
          </Tag>
        </Space>
      </div>
      <Row gutter={[40, 24]} wrap>
        <Col flex="1 1 480px" style={{ minWidth: 0 }}>
          <div style={{ display: 'flex', flexDirection: 'column', gap: 18 }}>
            {voteHintShown(d, status, user?.id) && (
              <Typography.Text type="secondary" data-testid="vote-hint">
                投票后显示 AI 总结和投票统计
              </Typography.Text>
            )}
            <AiSummaryCard claimId={claimId} detail={d} />
            <Tabs
              activeKey={tab}
              onChange={setTab}
              items={[
                {
                  key: 'evidence',
                  label: `事实证据 ${c.evidence_count}`,
                  children: (
                    <PagedSection<Evidence>
                      testId="evidence-section"
                      query={evidences}
                      empty="暂无证据"
                      render={(e) => <EvidenceItem e={e} claimId={claimId} />}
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
                      render={(x) => <CommentItem c={x} />}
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
          </div>
        </Col>
      </Row>
    </div>
  );
}
