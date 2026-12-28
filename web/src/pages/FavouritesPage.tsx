import { Space, Typography } from 'antd';
import { useSearchParams } from 'react-router-dom';
import { useSession } from '../auth/useSession';
import { FavouriteLists } from '../components/FavouriteLists';
import { pageParam } from '../lib/claimRules';

/**
 * Route `/favourites`, 我的收藏 (FR-CL-7; login only, FR-AC-8). The prototype has no screen of its own for it: the
 * same two lists as the profile tab 「我的收藏」 (`Profile.dc.html`), under one heading; the page lives in `?page=`.
 */
export default function FavouritesPage() {
  const state = useSession();
  const [params, setParams] = useSearchParams();
  const page = pageParam(params.get('page'));
  const onPage = (n: number) => {
    const next = new URLSearchParams(params);
    if (n <= 1) next.delete('page');
    else next.set('page', String(n));
    setParams(next);
  };
  // The route is login-only (`RequireLogin`), so the user is known here.
  const userId = state.user?.id ?? '';
  return (
    <Space direction="vertical" size={22} style={{ width: '100%' }}>
      <Typography.Title level={1} style={{ margin: 0, fontSize: 28 }}>
        我的收藏
      </Typography.Title>
      <FavouriteLists userId={userId} page={page} onPage={onPage} />
    </Space>
  );
}
