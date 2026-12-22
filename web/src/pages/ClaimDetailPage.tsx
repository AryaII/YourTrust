import { Alert, Button, Card, Empty, List, Progress, Result, Space, Spin, Tag, Typography } from 'antd';
import { useInfiniteQuery, useQuery } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { api } from '../api/client';
import type { components } from '../api/schema';
import { asUiError, unwrap } from '../api/query';
import { useRequireLogin, useSession } from '../auth/useSession';
import { QueryError } from '../components/QueryError';
import { DOMAIN_LABEL, verdictText } from '../lib/claimLabels';
import { credibilityPercent } from '../lib/claimRules';
import { formatTime } from '../lib/time';
import { safeHref } from '../lib/urlInput';

type ClaimDetail = components['schemas']['ClaimDetail'];
type ClaimStats = components['schemas']['ClaimStats'];
type Evidence = components['schemas']['Evidence'];
type Comment = components['schemas']['Comment'];

const PAGE_SIZE = 20;

/**
 * The two independent bars (FR-CL-3). Credibility is split between 可信 and 不可信; the like bar shows only
 * likes. Each bar reads only its own counts, so a change to one never moves the other. The like bar has no
 * percentage: the contract gives no base to divide `like_count` by (CI-C-002).
 */
function StatsBars({ stats }: { stats: ClaimStats }) {
  const c = credibilityPercent(stats);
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
        <Typography.Paragraph>{stats.like_count} 人喜欢</Typography.Paragraph>
      </div>
    </Space>
  );
}

/**
 * Without a credibility vote the page shows the vote buttons and no number at all (FR-CL-3, spec 13.2 and 8.1).
 * A guest gets the login prompt (FR-AC-8, trigger `vote`). Casting votes comes with FR-CL-4 (web PR 3); until
 * then the buttons are shown but disabled for a signed-in user.
 */
function VoteButtons({ detail }: { detail: ClaimDetail }) {
  const { status } = useSession();
  const guard = useRequireLogin();
  const guest = status !== 'user';
  if (!guest && !(detail.allowed_actions ?? []).includes('vote')) return null;
  const click = () => guard('vote', () => undefined);
  return (
    <Space direction="vertical" data-testid="vote-buttons">
      <Typography.Text type="secondary">投了可信度票后才能看到统计</Typography.Text>
      <Space wrap>
        <Button onClick={click} disabled={!guest}>
          可信
        </Button>
        <Button onClick={click} disabled={!guest}>
          不可信
        </Button>
        <Button onClick={click} disabled={!guest}>
          喜欢
        </Button>
      </Space>
      {!guest && <Typography.Text type="secondary">投票功能即将开放</Typography.Text>}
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
}: {
  title: string;
  count: number;
  testId: string;
  query: ReturnType<typeof usePaged<T>>;
  empty: string;
  render: (item: T) => JSX.Element;
}) {
  const items = query.data?.pages.flatMap((p) => p.items) ?? [];
  return (
    <Card title={`${title}（${count}）`} data-testid={testId}>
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
        </Space>
      </Card>
      <Card>
        <Space direction="vertical" style={{ width: '100%' }}>
          {d.stats ? <StatsBars stats={d.stats} /> : <VoteButtons detail={d} />}
          <MyVotes detail={d} />
        </Space>
      </Card>
      <PagedSection<Evidence>
        title="证据"
        count={c.evidence_count}
        testId="evidence-section"
        query={evidences}
        empty="暂无证据"
        render={(e) => <EvidenceItem e={e} />}
      />
      <PagedSection<Comment>
        title="评论"
        count={c.comment_count}
        testId="comment-section"
        query={comments}
        empty="还没有评论"
        render={(x) => (
          <List>
            <CommentItem c={x} />
          </List>
        )}
      />
    </Space>
  );
}
