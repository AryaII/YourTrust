import { Button, Card, Empty, List, Select, Space, Spin, Tag, Typography } from 'antd';
import { useQuery } from '@tanstack/react-query';
import { useNavigate, useSearchParams } from 'react-router-dom';
import { api } from '../api/client';
import { unwrap } from '../api/query';
import type { components } from '../api/schema';
import { useRequireLogin } from '../auth/useSession';
import { QueryError } from '../components/QueryError';
import {
  BOUNTY_STATUS_COLOR,
  BOUNTY_STATUS_LABEL,
  MODE_LABEL,
  cardTitle,
  type BountyStatus,
} from '../lib/bountyLabels';
import { DOMAIN_LABEL, type Domain } from '../lib/claimLabels';
import { pageParam } from '../lib/claimRules';
import { formatTime } from '../lib/time';

type BountySummary = components['schemas']['BountySummary'];

const PAGE_SIZE = 20;
/** `?status=all` lists every state; no `status` means the default, 「待接单」 only (spec 13.4 悬赏广场). */
const ALL = 'all';

/** Own keys only: `?status=toString` must not pass through the prototype chain. */
const own = (o: object, k: string) => Object.prototype.hasOwnProperty.call(o, k);
function isStatus(s: string | null): s is BountyStatus {
  return s !== null && own(BOUNTY_STATUS_LABEL, s);
}
function isDomain(s: string | null): s is Domain {
  return s !== null && own(DOMAIN_LABEL, s);
}

/**
 * One bounty card (spec 13.4 悬赏卡片): claim title (cut at 40 characters), reward, deadline, domain, reputation
 * threshold, state, poster. Guests see the card; opening it asks them to log in (the detail route is login only,
 * trigger `bounty_detail`).
 */
function BountyCard({ b }: { b: BountySummary }) {
  const navigate = useNavigate();
  return (
    <List.Item
      data-testid="bounty-card"
      style={{ cursor: 'pointer' }}
      onClick={() => navigate(`/bounties/${b.id}`)}
      extra={
        <Typography.Text strong style={{ fontSize: 18 }} data-testid="bounty-reward">
          {b.reward} 积分
        </Typography.Text>
      }
    >
      <List.Item.Meta
        title={<Typography.Text title={b.claim.title}>{cardTitle(b.claim.title)}</Typography.Text>}
        description={
          <Space wrap size={[8, 4]}>
            <Tag color={BOUNTY_STATUS_COLOR[b.status]}>{BOUNTY_STATUS_LABEL[b.status]}</Tag>
            <Tag>{DOMAIN_LABEL[b.claim.domain] ?? b.claim.domain}</Tag>
            <Tag>{MODE_LABEL[b.mode]}</Tag>
            <Typography.Text type="secondary">信誉门槛 {b.min_reputation}</Typography.Text>
            <Typography.Text type="secondary">截止 {formatTime(b.deadline)}</Typography.Text>
            <Typography.Text type="secondary">发起人 {b.poster.nickname}</Typography.Text>
          </Space>
        }
      />
    </List.Item>
  );
}

/**
 * Route `/bounties` (FR-BT-1 hall, readable by guests: FR-AC-8). By default only 「待接单」, newest first, 20 per
 * page; filter by state (or all states) and by domain. Filters and page live in the address (`?status=`,
 * `?domain=`, `?page=`). No bounty → 「暂无悬赏」 and the publish entry; a guest's publish click opens the login
 * prompt (trigger `bounty`).
 */
export default function BountyHallPage() {
  const [params, setParams] = useSearchParams();
  const navigate = useNavigate();
  const guard = useRequireLogin();
  const rawStatus = params.get('status');
  const status: BountyStatus | undefined =
    rawStatus === ALL ? undefined : isStatus(rawStatus) ? rawStatus : 'open';
  const domain = isDomain(params.get('domain')) ? (params.get('domain') as Domain) : undefined;
  const page = pageParam(params.get('page'));

  const q = useQuery({
    queryKey: ['bounties', 'hall', status ?? ALL, domain ?? '', page],
    queryFn: () =>
      unwrap(
        api.GET('/api/v1/bounties', {
          params: {
            query: {
              ...(status ? { status } : {}),
              ...(domain ? { domain } : {}),
              page,
              page_size: PAGE_SIZE,
            },
          },
        }),
      ),
  });

  const update = (next: { status?: string; domain?: string; page?: number }) => {
    const p = new URLSearchParams(params);
    for (const [k, v] of Object.entries(next)) {
      if (v === undefined || v === '' || (k === 'page' && v === 1) || (k === 'status' && v === 'open'))
        p.delete(k);
      else p.set(k, String(v));
    }
    if (!('page' in next)) p.delete('page');
    setParams(p);
  };
  const publish = () => guard('bounty', () => navigate('/bounties/new?from=hall'));

  return (
    <Card
      title="悬赏大厅"
      extra={
        <Button type="primary" onClick={publish}>
          发布悬赏
        </Button>
      }
    >
      <Space wrap style={{ marginBottom: 16 }}>
        <Select
          aria-label="状态"
          style={{ width: 140 }}
          value={rawStatus === ALL ? ALL : (status ?? 'open')}
          onChange={(v: string) => update({ status: v })}
          options={[
            { value: ALL, label: '全部状态' },
            ...(Object.keys(BOUNTY_STATUS_LABEL) as BountyStatus[]).map((s) => ({
              value: s,
              label: BOUNTY_STATUS_LABEL[s],
            })),
          ]}
        />
        <Select
          aria-label="领域"
          style={{ width: 140 }}
          value={domain ?? ''}
          onChange={(v: string) => update({ domain: v })}
          options={[
            { value: '', label: '全部领域' },
            ...(Object.keys(DOMAIN_LABEL) as Domain[]).map((d) => ({ value: d, label: DOMAIN_LABEL[d] })),
          ]}
        />
      </Space>
      {q.isPending ? (
        <Spin />
      ) : q.isError ? (
        <QueryError error={q.error} onRetry={() => void q.refetch()} />
      ) : q.data.items.length === 0 && page === 1 ? (
        <Empty description="暂无悬赏">
          <Button type="primary" onClick={publish}>
            发布悬赏
          </Button>
        </Empty>
      ) : (
        <>
          <List dataSource={q.data.items} rowKey="id" renderItem={(b) => <BountyCard b={b} />} />
          <Space style={{ marginTop: 16 }}>
            <Button disabled={page <= 1} onClick={() => update({ page: page - 1 })}>
              上一页
            </Button>
            <Typography.Text type="secondary">第 {page} 页</Typography.Text>
            <Button disabled={!q.data.has_more} onClick={() => update({ page: page + 1 })}>
              下一页
            </Button>
          </Space>
        </>
      )}
    </Card>
  );
}
