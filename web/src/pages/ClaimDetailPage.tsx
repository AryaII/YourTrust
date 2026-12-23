import { Alert, Button, Card, Empty, List, Progress, Result, Space, Spin, Tag, Typography } from 'antd';
import { useInfiniteQuery, useQuery } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { api } from '../api/client';
import type { components } from '../api/schema';
import { asUiError, unwrap } from '../api/query';
import { QueryError } from '../components/QueryError';
import { AiSummaryCard } from '../components/claim/AiSummaryCard';
import { BountyEntry } from '../components/claim/BountyEntry';
import { CommentForm } from '../components/claim/CommentForm';
import { EvidenceForm } from '../components/claim/EvidenceForm';
import { VotePanel } from '../components/claim/VotePanel';
import { DOMAIN_LABEL, verdictText } from '../lib/claimLabels';
import { credibilityPercent, likePercent } from '../lib/claimRules';
import { formatTime } from '../lib/time';
import { safeHref } from '../lib/urlInput';

type ClaimDetail = components['schemas']['ClaimDetail'];
type ClaimStats = components['schemas']['ClaimStats'];
type Evidence = components['schemas']['Evidence'];
type Comment = components['schemas']['Comment'];

const PAGE_SIZE = 20;

/**
 * The two independent bars (FR-CL-3). Credibility is split between 可信 and 不可信; the like bar shows only
 * likes, as a share of the people who voted on the claim at all (`participant_count`, CI-C-002 (1)). Each bar
 * reads only its own counts, so a change to one never moves the other.
 */
function StatsBars({ stats }: { stats: ClaimStats }) {
  const c = credibilityPercent(stats);
  const like = likePercent(stats);
  return (
    <Space direction="vertical" style={{ width: '100%' }} data-testid="claim-stats">
      <div data-testid="credibility-bar">
        <Typography.Text strong>可信度</Typography.Text>
        {c.total === 0 ? (
          <Typography.Paragraph type="secondary">还没有可信度投票</Typography.Paragraph>
        ) : (
          <>
            <Progress
              percent={c.credible}
              showInfo={false}
              strokeColor="#52c41a"
              trailColor="#ff7875"
              aria-label={`可信 ${c.credible}%`}
            />
            <Space size="large">
              <Typography.Text>
                可信 {c.credible}%（{stats.credible_count} 票）
              </Typography.Text>
              <Typography.Text>
                不可信 {c.notCredible}%（{stats.not_credible_count} 票）
              </Typography.Text>
            </Space>
          </>
        )}
      </div>
      <div data-testid="like-bar">
        <Typography.Text strong>喜爱度</Typography.Text>
        {like === null ? (
          <Typography.Paragraph type="secondary">还没有人投票</Typography.Paragraph>
        ) : (
          <>
            <Progress percent={like} showInfo={false} strokeColor="#eb2f96" aria-label={`喜爱度 ${like}%`} />
            <Typography.Text>
              喜爱度 {like}%（{stats.like_count} 人喜欢）
            </Typography.Text>
          </>
        )}
      </div>
    </Space>
  );
}

function MyVotes({ detail }: { detail: ClaimDetail }) {
  const v = detail.my_votes;
  if (!v) return null;
  const parts: string[] = [];
  if (v.credibility) parts.push(v.credibility === 'credible' ? '你投了：可信' : '你投了：不可信');
  if (v.like) parts.push('你喜欢这条说法');
  return parts.length ? <Typography.Text type="secondary">{parts.join('；')}</Typography.Text> : null;
}

function formatSize(bytes: number): string {
  if (bytes >= 1024 * 1024) return `${(bytes / 1024 / 1024).toFixed(1)} MB`;
  return `${Math.max(1, Math.round(bytes / 1024))} KB`;
}

/** An outside link: http(s) only, opened in a new tab without referrer or opener. Anything else is text. */
function ExternalLink({ url, children }: { url: string; children?: string }) {
  const href = safeHref(url);
  if (!href) return <Typography.Text>{children ?? url}</Typography.Text>;
  return (
    <Typography.Link href={href} target="_blank" rel="noopener noreferrer nofollow ugc">
      {children ?? url}
    </Typography.Link>
  );
}

function EvidenceItem({ e }: { e: Evidence }) {
  if (e.status === 'folded') {
    return (
      <Card size="small" data-testid="evidence">
        <Typography.Text type="secondary">该证据已折叠</Typography.Text>
      </Card>
    );
  }
  return (
    <Card size="small" data-testid="evidence">
      <Space direction="vertical" size={4} style={{ width: '100%' }}>
        <Space wrap>
          <Tag color={e.stance === 'support' ? 'green' : 'red'}>
            {e.stance === 'support' ? '支持' : '反驳'}
          </Tag>
          <Link to={`/users/${e.author.id}`}>{e.author.nickname}</Link>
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
        {e.materials.length > 0 && (
          <Space wrap>
            <Typography.Text>材料：</Typography.Text>
            {e.materials.map((m, i) => (
              <ExternalLink key={m.id} url={m.download_url}>
                {`${m.mime === 'application/pdf' ? 'PDF' : '图片'} ${i + 1}（${formatSize(m.size_bytes)}）`}
              </ExternalLink>
            ))}
          </Space>
        )}
      </Space>
    </Card>
  );
}

function CommentItem({ c }: { c: Comment }) {
  return (
    <List.Item data-testid="comment" style={{ display: 'block' }}>
      <Space>
        <Link to={`/users/${c.user.id}`}>{c.user.nickname}</Link>
        <Typography.Text type="secondary">{formatTime(c.created_at)}</Typography.Text>
      </Space>
      <Typography.Paragraph style={{ whiteSpace: 'pre-wrap', marginBottom: 0 }}>
        {c.body}
      </Typography.Paragraph>
    </List.Item>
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
  title,
  count,
  testId,
  query,
  empty,
  render,
  form,
}: {
  title: string;
  count: number;
  testId: string;
  query: ReturnType<typeof usePaged<T>>;
  empty: string;
  render: (item: T) => JSX.Element;
  /** The section's write form (evidence or comment), above the list. */
  form?: JSX.Element;
}) {
  const items = query.data?.pages.flatMap((p) => p.items) ?? [];
  return (
    <Card title={`${title}（${count}）`} data-testid={testId}>
      {form && <div style={{ marginBottom: 16 }}>{form}</div>}
      {query.isPending ? (
        <Spin />
      ) : query.isError && items.length === 0 ? (
        <QueryError error={query.error} onRetry={() => void query.refetch()} />
      ) : items.length === 0 ? (
        <Empty description={empty} />
      ) : (
        <Space direction="vertical" style={{ width: '100%' }}>
          {items.map((it) => (
            <div key={it.id}>{render(it)}</div>
          ))}
          {query.isError && <QueryError error={query.error} />}
          {query.hasNextPage && (
            <Button loading={query.isFetchingNextPage} onClick={() => void query.fetchNextPage()}>
              加载更多
            </Button>
          )}
        </Space>
      )}
    </Card>
  );
}

/**
 * Route `/claims/:claimId` (FR-CL-3): the claim, its credibility and like bars (only once the caller has voted
 * credibility, or for the claim's creator: CI-B-004 (7); the page shows `stats` whenever the server sends them),
 * evidence and comments in two separate lists with separate counts (spec 13.2). Guests can read it (FR-AC-8).
 * A folded claim answers 404 to everyone but its author (CI-B-004 (3)).
 */
export default function ClaimDetailPage() {
  const { claimId = '' } = useParams();
  const path = { params: { path: { claim_id: claimId } } };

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
    <Space direction="vertical" size="middle" style={{ width: '100%' }}>
      {c.status === 'folded' && (
        <Alert type="warning" showIcon message="该说法已折叠，只有你和管理员能看到" data-testid="folded" />
      )}
      <Card>
        <Typography.Title level={3} style={{ marginTop: 0 }}>
          {c.title}
        </Typography.Title>
        <Space wrap>
          <Tag>{DOMAIN_LABEL[c.domain] ?? c.domain}</Tag>
          <Tag color={c.verdict_state === 'final' ? 'blue' : undefined}>{verdictText(c)}</Tag>
          <Typography.Text type="secondary">
            发起人 <Link to={`/users/${d.creator.id}`}>{d.creator.nickname}</Link>
          </Typography.Text>
          <Typography.Text type="secondary">{formatTime(c.created_at)}</Typography.Text>
          {d.sources_count !== undefined && (
            <Typography.Text type="secondary">关联网址 {d.sources_count}</Typography.Text>
          )}
          <BountyEntry claimId={claimId} allowed={allowed.includes('create_bounty')} />
        </Space>
      </Card>
      <Card>
        <Space direction="vertical" style={{ width: '100%' }}>
          {d.stats && <StatsBars stats={d.stats} />}
          <VotePanel claimId={claimId} detail={d} />
          <MyVotes detail={d} />
        </Space>
      </Card>
      <AiSummaryCard claimId={claimId} detail={d} />
      <PagedSection<Evidence>
        title="证据"
        count={c.evidence_count}
        testId="evidence-section"
        query={evidences}
        empty="暂无证据"
        render={(e) => <EvidenceItem e={e} />}
        form={<EvidenceForm claimId={claimId} allowed={allowed.includes('add_evidence')} />}
      />
      <PagedSection<Comment>
        title="评论"
        count={c.comment_count}
        testId="comment-section"
        query={comments}
        empty="还没有评论"
        form={<CommentForm claimId={claimId} allowed={allowed.includes('comment')} />}
        render={(x) => (
          <List>
            <CommentItem c={x} />
          </List>
        )}
      />
    </Space>
  );
}
