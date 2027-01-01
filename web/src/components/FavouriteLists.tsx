import { Button, Col, Row, Space, Spin, Typography, theme } from 'antd';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useEffect, useRef, useState, type ReactNode } from 'react';
import { Link } from 'react-router-dom';
import { api, session } from '../api/client';
import { errorText, networkError, toUiError } from '../api/errors';
import { unwrap } from '../api/query';
import {
  FAVOURITES_KEY,
  FAV_EMPTY,
  FAV_UNTITLED,
  favouriteHref,
  favouritesKey,
  type FavouriteRow,
  type FavouriteTarget,
} from '../lib/favourites';
import { formatTime } from '../lib/time';
import { QueryError, RefetchError } from './QueryError';

export const FAV_PAGE_SIZE = 20;

const HEADING: Record<FavouriteTarget, string> = { claim: '收藏的说法', bounty: '收藏的悬赏' };

/** One saved claim or bounty: the title as the link, when it was saved, and 取消收藏 (prototype `Profile.dc.html`). */
function Row1({ r }: { r: FavouriteRow }) {
  const { token } = theme.useToken();
  const qc = useQueryClient();
  const inFlight = useRef(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const remove = async () => {
    if (inFlight.current) return;
    const by = session.getState().user?.id ?? null;
    const same = () => (session.getState().user?.id ?? null) === by;
    inFlight.current = true;
    setBusy(true);
    setError(null);
    try {
      const res = await api.DELETE('/api/v1/favourites/{favourite_id}', {
        params: { path: { favourite_id: r.id } },
      });
      if (!same()) return;
      // 404: removed already (another tab, CI-B-023 (3)); either way the list is read again.
      if (res.data !== undefined || res.response.status === 404) {
        void qc.invalidateQueries({ queryKey: FAVOURITES_KEY });
        // The claim page reads `my_favourite_id` again when it is opened next.
        if (r.target_type === 'claim')
          void qc.invalidateQueries({ queryKey: ['claims', r.target_id, 'detail'] });
        return;
      }
      setError(errorText(toUiError(res.error, res.response)));
    } catch {
      if (same()) setError(networkError().message);
    } finally {
      inFlight.current = false;
      setBusy(false);
    }
  };

  return (
    <article
      data-testid={`favourite-${r.target_type}`}
      style={{
        border: `${token.lineWidth}px ${token.lineType} ${token.colorBorder}`,
        borderRadius: token.borderRadiusLG,
        padding: token.padding,
        display: 'flex',
        flexDirection: 'column',
        gap: token.marginXS,
      }}
    >
      <Link to={favouriteHref(r)} style={{ fontWeight: 700 }}>
        {r.title ?? FAV_UNTITLED[r.target_type]}
      </Link>
      <Typography.Text type="secondary">{`收藏于 ${formatTime(r.created_at)}`}</Typography.Text>
      <Button
        size="large"
        loading={busy}
        onClick={() => void remove()}
        // Every row has this button: the name says which one it removes (review finding 3).
        aria-label={`取消收藏：${r.title ?? FAV_UNTITLED[r.target_type]}`}
        style={{ alignSelf: 'flex-start' }}
      >
        取消收藏
      </Button>
      {error && (
        <Typography.Text type="danger" role="alert">
          {error}
        </Typography.Text>
      )}
    </article>
  );
}

function Section({ target, rows }: { target: FavouriteTarget; rows: FavouriteRow[] }) {
  const { token } = theme.useToken();
  return (
    <section
      data-testid={`favourites-${target}`}
      style={{ display: 'flex', flexDirection: 'column', gap: token.marginSM }}
    >
      <Typography.Title level={2} style={{ margin: 0, fontSize: token.fontSizeLG }}>
        {HEADING[target]}
      </Typography.Title>
      {rows.length === 0 ? (
        <Typography.Text type="secondary" data-testid={`favourites-${target}-empty`}>
          {FAV_EMPTY[target]}
        </Typography.Text>
      ) : (
        rows.map((r) => <Row1 key={r.id} r={r} />)
      )}
    </section>
  );
}

/**
 * 我的收藏 (FR-CL-7), on `/favourites` and in the profile tab 「我的收藏」: the two columns of the prototype
 * (`Profile.dc.html`), 收藏的说法 and 收藏的悬赏, from one `listFavourites` page (newest first, 20 a page) split by
 * `target_type`; 上一页 / 下一页 page the whole list. Each row shows its `title` (no request per row, CI-B-023 (4));
 * the prototype's state chip and progress need the target and are not shown (CI-C-017 (3)).
 */
export function FavouriteLists({
  userId,
  page,
  onPage,
}: {
  userId: string;
  page: number;
  onPage: (page: number) => void;
}) {
  const q = useQuery({
    queryKey: favouritesKey(userId, page),
    queryFn: () =>
      unwrap(api.GET('/api/v1/favourites', { params: { query: { page, page_size: FAV_PAGE_SIZE } } })),
  });
  // A later page that became empty (its last row removed) goes back one page, so the lists do not read as if
  // nothing were saved (review nit 6).
  const emptyLater = q.isSuccess && q.data.items.length === 0 && page > 1;
  useEffect(() => {
    if (emptyLater) onPage(page - 1);
  }, [emptyLater, onPage, page]);
  let body: ReactNode;
  if (q.isPending) body = <Spin />;
  else if (q.isLoadingError) body = <QueryError error={q.error} onRetry={() => void q.refetch()} />;
  else {
    const rows = q.data.items;
    body = (
      <Space direction="vertical" size={22} style={{ width: '100%' }}>
        <Row gutter={[48, 22]}>
          <Col xs={24} lg={10}>
            <Section target="claim" rows={rows.filter((r) => r.target_type === 'claim')} />
          </Col>
          <Col xs={24} lg={14}>
            <Section target="bounty" rows={rows.filter((r) => r.target_type === 'bounty')} />
          </Col>
        </Row>
        {(page > 1 || q.data.has_more) && (
          <Space>
            <Button disabled={page <= 1} onClick={() => onPage(page - 1)}>
              上一页
            </Button>
            <Typography.Text type="secondary">第 {page} 页</Typography.Text>
            <Button disabled={!q.data.has_more} onClick={() => onPage(page + 1)}>
              下一页
            </Button>
          </Space>
        )}
      </Space>
    );
  }
  return (
    <div data-testid="favourite-lists">
      {/* CI-C-020: a failed refetch (after 取消收藏) keeps the lists, with the bar above them. */}
      <RefetchError query={q} />
      {body}
    </div>
  );
}
