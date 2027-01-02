import { Alert, Button, Card, Empty, List, Space, Spin, Statistic, Tag, Typography } from 'antd';
import { FALLBACK_MESSAGE } from '../api/errors';
import { useInfiniteQuery, useQuery } from '@tanstack/react-query';
import { useNavigate } from 'react-router-dom';
import { api } from '../api/client';
import { unwrap } from '../api/query';
import type { components } from '../api/schema';
import { QueryError, RefetchError } from '../components/QueryError';
import { formatTime } from '../lib/time';

type LedgerEntry = components['schemas']['LedgerEntryView'];

const PAGE_SIZE = 20;

/**
 * A ledger line for the user (docs/conventions.md §3): every account is credit-normal, so a credit adds to the
 * account and a debit takes from it. Amounts are integers; the description is the server's plain text.
 */
function LedgerItem({ e }: { e: LedgerEntry }) {
  const plus = e.direction === 'credit';
  return (
    <List.Item data-testid="ledger-entry">
      <Space direction="vertical" size={0} style={{ flex: 1 }}>
        <Typography.Text>{e.description}</Typography.Text>
        <Typography.Text type="secondary">{formatTime(e.created_at)}</Typography.Text>
      </Space>
      <Space>
        <Tag>{e.account_kind === 'frozen' ? '冻结' : '可用'}</Tag>
        <Typography.Text strong type={plus ? 'success' : 'danger'} data-testid="ledger-amount">
          {`${plus ? '+' : '−'}${e.amount}`}
        </Typography.Text>
      </Space>
    </List.Item>
  );
}

/**
 * Route `/wallet` (FR-AC-3, login only): available and frozen points, the entries to top up and to publish a
 * bounty, and the ledger newest first with 「加载更多」. Points are always whole numbers. While
 * `frozen_by_reconcile` is true (CI-A-037 (7)) a notice says that spending is stopped and income still arrives.
 */
export default function WalletPage() {
  const navigate = useNavigate();
  const wallet = useQuery({
    queryKey: ['wallet'],
    queryFn: () => unwrap(api.GET('/api/v1/wallet')),
  });
  const ledger = useInfiniteQuery({
    queryKey: ['wallet', 'ledger'],
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET('/api/v1/wallet/ledger', { params: { query: { page: pageParam, page_size: PAGE_SIZE } } }),
      ),
    initialPageParam: 1,
    getNextPageParam: (last) => (last.has_more ? last.page + 1 : undefined),
  });
  const entries = ledger.data?.pages.flatMap((p) => p.items) ?? [];

  return (
    <Space direction="vertical" size="middle" style={{ width: '100%' }}>
      <Card title="我的积分">
        {wallet.isPending ? (
          <Spin />
        ) : wallet.isLoadingError ? (
          <QueryError error={wallet.error} onRetry={() => void wallet.refetch()} />
        ) : (
          <>
            {/* CI-C-020: a failed refetch keeps the balance, with the bar above it. */}
            <RefetchError query={wallet} />
            {wallet.data.frozen_by_reconcile === true && (
              <Alert
                type="warning"
                showIcon
                style={{ marginBottom: 12 }}
                data-testid="account-frozen"
                message={FALLBACK_MESSAGE.ACCOUNT_FROZEN}
                description="核对期间不能发布悬赏、打赏或兑换商品；收到的积分照常入账。"
              />
            )}
            <Space size="large" wrap>
              <Statistic
                title="可用积分"
                value={wallet.data.available}
                groupSeparator=""
                data-testid="available"
              />
              <Statistic title="冻结积分" value={wallet.data.frozen} groupSeparator="" data-testid="frozen" />
              <Space>
                <Button type="primary" onClick={() => navigate('/wallet/topup')}>
                  充值
                </Button>
                <Button onClick={() => navigate('/bounties/new?from=wallet')}>发布悬赏</Button>
              </Space>
            </Space>
          </>
        )}
        <Typography.Paragraph type="secondary" style={{ marginTop: 12, marginBottom: 0 }}>
          冻结积分是发布悬赏时冻结的赏金和补偿金，悬赏结束后按结果结算或解冻。
        </Typography.Paragraph>
      </Card>
      <Card title="积分流水" data-testid="ledger">
        {ledger.isPending ? (
          <Spin />
        ) : ledger.isLoadingError ? (
          <QueryError error={ledger.error} onRetry={() => void ledger.refetch()} />
        ) : (
          <>
            {/* CI-C-020: a failed refetch or 加载更多 keeps the entries, with the bar above them. */}
            <RefetchError
              query={ledger}
              onRetry={ledger.isFetchNextPageError ? () => void ledger.fetchNextPage() : undefined}
            />
            {entries.length === 0 ? (
              <Empty description="还没有积分流水" />
            ) : (
              <List dataSource={entries} rowKey="id" renderItem={(e) => <LedgerItem e={e} />} />
            )}
            {ledger.hasNextPage && (
              <Button loading={ledger.isFetchingNextPage} onClick={() => void ledger.fetchNextPage()}>
                加载更多
              </Button>
            )}
          </>
        )}
      </Card>
    </Space>
  );
}
