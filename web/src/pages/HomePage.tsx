import { Button, Empty, List, Space, Spin, Typography } from 'antd';
import { useQuery } from '@tanstack/react-query';
import { useSearchParams } from 'react-router-dom';
import { api } from '../api/client';
import { unwrap } from '../api/query';
import { ClaimCard } from '../components/ClaimCard';
import { QueryError } from '../components/QueryError';
import { StartClaimButton } from '../components/StartClaimEntry';
import { HOT_MAX_PAGE, pageParam } from '../lib/claimRules';

/**
 * Route `/` (FR-CL-1): the hot list, in the server's order (hot_score descending, ties newest first; the
 * client never re-sorts). Guests can read it (FR-AC-8). The server falls back to its PostgreSQL snapshot when
 * Redis is down (E35), so the page looks the same. An open page refetches every minute, matching the
 * server's one-minute refresh. 「发起核实」 sits above the list (a guest gets the login prompt).
 */
export default function HomePage() {
  const [params, setParams] = useSearchParams();
  const page = pageParam(params.get('page'), HOT_MAX_PAGE);

  const q = useQuery({
    queryKey: ['claims', 'hot', page],
    queryFn: () => unwrap(api.GET('/api/v1/claims/hot', { params: { query: { page } } })),
    refetchInterval: 60_000,
  });

  const go = (p: number) => setParams(p === 1 ? {} : { page: String(p) });

  return (
    <Space direction="vertical" size="middle" style={{ width: '100%' }}>
      <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 16 }}>
        <Typography.Title level={3} style={{ margin: 0 }}>
          热点
        </Typography.Title>
        <StartClaimButton />
      </div>
      {q.isPending ? (
        <Spin />
      ) : q.isError ? (
        <QueryError error={q.error} onRetry={() => void q.refetch()} />
      ) : q.data.items.length === 0 && page === 1 ? (
        <Empty description="暂时没有热点">
          <Typography.Text type="secondary">点右上方「发起核实」，来发起第一条核实吧</Typography.Text>
        </Empty>
      ) : (
        <>
          <List
            dataSource={q.data.items}
            locale={{ emptyText: '这一页没有内容' }}
            renderItem={(c, i) => (
              <List.Item key={c.id} style={{ border: 'none', padding: '4px 0' }}>
                <div style={{ display: 'flex', gap: 12, width: '100%', alignItems: 'center' }}>
                  <Typography.Text type="secondary" style={{ width: 32, textAlign: 'right' }}>
                    {(page - 1) * q.data.page_size + i + 1}
                  </Typography.Text>
                  <div style={{ flex: 1 }}>
                    <ClaimCard claim={c} />
                  </div>
                </div>
              </List.Item>
            )}
          />
          <Space>
            <Button disabled={page <= 1} onClick={() => go(page - 1)}>
              上一页
            </Button>
            <Typography.Text type="secondary">第 {page} 页</Typography.Text>
            <Button disabled={!q.data.has_more || page >= HOT_MAX_PAGE} onClick={() => go(page + 1)}>
              下一页
            </Button>
          </Space>
        </>
      )}
    </Space>
  );
}
