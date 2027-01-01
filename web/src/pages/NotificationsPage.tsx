import { useState } from 'react';
import { Alert, Badge, Button, Card, Empty, List, Segmented, Space, Spin, Typography } from 'antd';
import { useInfiniteQuery, useMutation, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { api } from '../api/client';
import { errorText } from '../api/errors';
import { asUiError, unwrap } from '../api/query';
import type { components } from '../api/schema';
import { useSession } from '../auth/useSession';
import { QueryError, RefetchError } from '../components/QueryError';
import { ME_KEY, useMe } from '../lib/me';
import {
  NOTIFICATIONS_KEY,
  NOTIFICATIONS_PAGE_SIZE,
  isUnread,
  notificationHref,
  notificationTitle,
  type Notification,
} from '../lib/notifications';
import { formatTime } from '../lib/time';

type MarkRead = components['schemas']['MarkReadRequest'];
type Filter = 'all' | 'unread';

export const MSG_NO_UNREAD = '没有未读消息';
export const MSG_EMPTY = '还没有通知';

/**
 * Route `/notifications` (FR-AC-5, prototype `docs/prototype/Notice.dc.html`): 「通知中心」 with the unread count,
 * 「全部标为已读」, the filter 全部 / 未读 and the list newest first with 「加载更多」. An unread row has a red dot and
 * its own 「标为已读」. 未读 asks the server (`unread_only=true`); the count is `UserMe.unread_notifications`
 * (CI-C-016 (5)).
 */
export default function NotificationsPage() {
  return <NotificationCenter />;
}

/** The notification list; also the 「通知」 tab of the own profile page (FR-AC-7, CI-O-004 (5)). */
export function NotificationCenter({ embedded = false }: { embedded?: boolean }) {
  const qc = useQueryClient();
  const s = useSession();
  const userId = s.status === 'user' ? s.user.id : '';
  const me = useMe(userId, s.status === 'user', false, true);
  const [filter, setFilter] = useState<Filter>('all');
  const list = useInfiniteQuery({
    queryKey: [...NOTIFICATIONS_KEY, filter],
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET('/api/v1/notifications', {
          params: {
            query: {
              page: pageParam,
              page_size: NOTIFICATIONS_PAGE_SIZE,
              ...(filter === 'unread' ? { unread_only: true } : {}),
            },
          },
        }),
      ),
    initialPageParam: 1,
    getNextPageParam: (last) => (last.has_more ? last.page + 1 : undefined),
  });
  const mark = useMutation({
    mutationFn: (body: MarkRead) => unwrap(api.POST('/api/v1/notifications/read', { body })),
    // Read again from the server: the lists, the count and the header's dot follow the stored state.
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: NOTIFICATIONS_KEY });
      void qc.invalidateQueries({ queryKey: ME_KEY });
    },
  });

  const items = list.data?.pages.flatMap((p) => p.items) ?? [];
  // The server's count; a server without CI-C-016 (5) sends none, then the loaded unread rows are counted.
  const serverCount = me.data?.unread_notifications;
  const loadedUnread = items.filter(isUnread).length;
  const unread = serverCount ?? loadedUnread;
  const unreadText =
    unread === 0
      ? MSG_NO_UNREAD
      : serverCount === undefined && list.hasNextPage
        ? `至少 ${unread} 条未读`
        : `${unread} 条未读`;
  // With data, not only after a successful last read: a failed refetch keeps the rows (CI-C-020).
  const shown = list.data !== undefined;
  const countReady = serverCount !== undefined || shown;

  return (
    <Space direction="vertical" size="middle" style={{ width: '100%', maxWidth: 880 }}>
      <Space wrap style={{ width: '100%', justifyContent: 'space-between' }}>
        <Space align="baseline" size="middle">
          <Typography.Title level={embedded ? 4 : 2} style={{ margin: 0 }}>
            通知中心
          </Typography.Title>
          {countReady && (
            <Typography.Text type="secondary" role="status" data-testid="unread-count">
              {unreadText}
            </Typography.Text>
          )}
        </Space>
        <Button
          onClick={() => mark.mutate({ all: true })}
          loading={mark.isPending && mark.variables?.all === true}
          disabled={!shown || (unread === 0 && loadedUnread === 0) || mark.isPending}
        >
          全部标为已读
        </Button>
      </Space>
      <Segmented<Filter>
        value={filter}
        onChange={setFilter}
        options={[
          { value: 'all', label: '全部' },
          { value: 'unread', label: '未读' },
        ]}
      />
      {mark.isError && <Alert type="error" showIcon message={errorText(asUiError(mark.error))} />}
      {list.isPending ? (
        <Spin />
      ) : list.isLoadingError ? (
        <QueryError error={list.error} onRetry={() => void list.refetch()} />
      ) : (
        <Card styles={{ body: { padding: 0 } }}>
          {/* CI-C-020: a failed refetch (after 标为已读) or 加载更多 keeps the rows, with the bar above them. */}
          <RefetchError
            query={list}
            onRetry={list.isFetchNextPageError ? () => void list.fetchNextPage() : undefined}
          />
          <List
            dataSource={items}
            locale={{
              emptyText: <Empty description={filter === 'unread' ? MSG_NO_UNREAD : MSG_EMPTY} />,
            }}
            renderItem={(n) => (
              <NotificationRow n={n} busy={mark.isPending} onRead={() => mark.mutate({ ids: [n.id] })} />
            )}
          />
          {list.hasNextPage && (
            <div style={{ textAlign: 'center', padding: 12 }}>
              <Button onClick={() => void list.fetchNextPage()} loading={list.isFetchingNextPage}>
                加载更多
              </Button>
            </div>
          )}
        </Card>
      )}
    </Space>
  );
}

/**
 * One row: the server's `title` (or the category label), its `body`, the time. The title and body are plain text.
 * With a `link` the title leads to that page, and following it marks an unread row read.
 */
function NotificationRow({ n, busy, onRead }: { n: Notification; busy: boolean; onRead: () => void }) {
  const unread = isUnread(n);
  const href = notificationHref(n.link);
  const title = notificationTitle(n);
  return (
    <List.Item
      data-testid="notification"
      data-unread={unread ? 'true' : 'false'}
      style={{ padding: '12px 16px', alignItems: 'flex-start' }}
      actions={
        unread
          ? [
              <Button key="read" type="link" size="small" disabled={busy} onClick={onRead}>
                标为已读
              </Button>,
            ]
          : []
      }
    >
      <Space align="start">
        <Badge status={unread ? 'error' : 'default'} style={{ visibility: unread ? 'visible' : 'hidden' }} />
        <Space direction="vertical" size={0}>
          {href ? (
            <Link
              to={href}
              data-testid="notification-link"
              onClick={() => {
                if (unread && !busy) onRead();
              }}
            >
              <Typography.Text strong={unread} style={{ color: 'inherit' }}>
                {title}
              </Typography.Text>
            </Link>
          ) : (
            <Typography.Text strong={unread}>{title}</Typography.Text>
          )}
          {n.body && (
            <Typography.Text style={{ whiteSpace: 'pre-wrap' }} data-testid="notification-body">
              {n.body}
            </Typography.Text>
          )}
          <Typography.Text type="secondary">{formatTime(n.created_at)}</Typography.Text>
        </Space>
      </Space>
    </List.Item>
  );
}
