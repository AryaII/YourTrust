import { Space, Spin, Typography } from 'antd';
import { useSearchParams } from 'react-router-dom';
import { useSession } from '../auth/useSession';
import { ShopPanel } from '../components/shop/ShopPanel';
import { pageParam } from '../lib/claimRules';

/**
 * Route `/shop`, 积分商城 (FR-AC-4; login only, the route's gate shows a guest the login prompt). The same panel as
 * the profile tab 「积分商城」; the page of 兑换记录 lives in the address (`?page=`).
 */
export default function ShopPage() {
  const session = useSession();
  const [params, setParams] = useSearchParams();
  if (session.status !== 'user') return <Spin />;
  const onPage = (n: number) => {
    const next = new URLSearchParams(params);
    if (n <= 1) next.delete('page');
    else next.set('page', String(n));
    setParams(next);
  };
  return (
    <Space direction="vertical" size={22} style={{ width: '100%' }}>
      <Typography.Title level={1} style={{ margin: 0, fontSize: 28 }}>
        积分商城
      </Typography.Title>
      <ShopPanel userId={session.user.id} page={pageParam(params.get('page'))} onPage={onPage} />
    </Space>
  );
}
