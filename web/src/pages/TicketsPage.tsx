import { useRef, useState } from 'react';
import { Alert, Button, Card, Form, Input, Space, Spin, Typography } from 'antd';
import { useInfiniteQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useSearchParams } from 'react-router-dom';
import { api } from '../api/client';
import { networkError, toUiError } from '../api/errors';
import { unwrap } from '../api/query';
import type { components } from '../api/schema';
import { applyFieldErrors } from '../auth/formErrors';
import { useSession } from '../auth/useSession';
import { QueryError, RefetchError } from '../components/QueryError';
import { AppealBox } from '../components/moderation/AppealBox';
import { TicketProgress } from '../components/moderation/TicketProgress';
import { useIntentKey } from '../lib/intentKey';
import {
  CONTACT_BODY_MAX,
  CONTACT_BODY_MIN,
  CONTACT_SUBJECT_MAX,
  CONTACT_SUBJECT_MIN,
  MY_TICKETS_KEY,
  lengthError,
} from '../lib/moderation';
import { formatTime } from '../lib/time';

type ContactRequest = components['schemas']['ContactRequest'];
type TicketView = components['schemas']['TicketView'];

const PAGE_SIZE = 20;
export const MSG_NO_TICKETS = '还没有工单。举报、申诉、咨询和仲裁申请都会出现在这里。';

/**
 * Route `/tickets`, 审核中心 (FR-MD-6: one entry for 我的工单, 联系审核团队, 提交申诉, 申请仲裁). 我的工单 lists
 * `listMyTickets`, newest first as the server sends them, each with its progress (FR-MD-3). The contact form sends
 * `contactModerators` with an `Idempotency-Key` per intent; a new ticket reads the list again. There is no prototype
 * screen for this page (`Report.dc.html` links to a `Moderation.dc.html` that the prototype does not have), so it
 * uses the layout of the other account pages: the list on the left, the forms and the rules on the right.
 */
export default function TicketsPage() {
  const state = useSession();
  const userId = state.status === 'user' ? state.user.id : '';
  return (
    <Space direction="vertical" size="middle" style={{ width: '100%' }}>
      <Typography.Title level={2} style={{ margin: 0 }}>
        审核中心
      </Typography.Title>
      <div style={{ display: 'flex', flexWrap: 'wrap', gap: 24, alignItems: 'flex-start' }}>
        <div style={{ flex: '2 1 480px', minWidth: 0 }}>{userId && <MyTickets userId={userId} />}</div>
        <Space direction="vertical" size="middle" style={{ flex: '1 1 300px' }}>
          <ContactForm />
          <Card size="small" title="提交申诉">
            <Space direction="vertical" size={4}>
              <Typography.Text>
                对处理结果有异议，在「我的工单」里找到那张工单，点「申诉」。结果发出后 7 天内可以申诉一次。
              </Typography.Text>
              <Typography.Text>由没参与原处理的审核员复核；申诉期间原处理保持不变。</Typography.Text>
            </Space>
          </Card>
          <Card size="small" title="申请仲裁">
            <Space direction="vertical" size={4}>
              <Typography.Text>
                悬赏验收不通过、你不接受结果时，在那个悬赏的详情页点「申请仲裁」。每个悬赏只能申请一次。
              </Typography.Text>
              <Link to="/bounties">去悬赏广场</Link>
            </Space>
          </Card>
        </Space>
      </div>
    </Space>
  );
}

/** 我的工单: every ticket of the reader, with 「加载更多」 while `has_more`. */
function MyTickets({ userId }: { userId: string }) {
  // `?appeal=<ticket id>` opens that ticket's appeal form (a link from a notification about a decision).
  const [params] = useSearchParams();
  const appealId = params.get('appeal');
  const list = useInfiniteQuery({
    queryKey: [...MY_TICKETS_KEY, userId],
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET('/api/v1/tickets/mine', { params: { query: { page: pageParam, page_size: PAGE_SIZE } } }),
      ),
    initialPageParam: 1,
    getNextPageParam: (last) => (last.has_more ? last.page + 1 : undefined),
  });
  const items = list.data?.pages.flatMap((p) => p.items) ?? [];
  return (
    <Card title="我的工单" data-testid="my-tickets">
      {list.isPending ? (
        <Spin />
      ) : list.isLoadingError ? (
        <QueryError error={list.error} onRetry={() => void list.refetch()} />
      ) : items.length === 0 ? (
        <>
          <RefetchError query={list} />
          <Typography.Text type="secondary">{MSG_NO_TICKETS}</Typography.Text>
        </>
      ) : (
        <Space direction="vertical" size="large" style={{ width: '100%' }}>
          {/* CI-C-020: a failed refetch or 加载更多 keeps the rows, with the bar above them. */}
          <RefetchError
            query={list}
            onRetry={list.isFetchNextPageError ? () => void list.fetchNextPage() : undefined}
          />
          {items.map((t) => (
            <TicketRow key={t.id} t={t} appealOpen={t.id === appealId} />
          ))}
          {list.hasNextPage && (
            <Button onClick={() => void list.fetchNextPage()} loading={list.isFetchingNextPage}>
              加载更多
            </Button>
          )}
        </Space>
      )}
    </Card>
  );
}

function TicketRow({ t, appealOpen }: { t: TicketView; appealOpen: boolean }) {
  return (
    <div data-testid="ticket-row" data-ticket-id={t.id}>
      <Space direction="vertical" size={8} style={{ width: '100%' }}>
        <TicketProgress t={t} />
        <AppealBox t={t} open={appealOpen} />
      </Space>
    </div>
  );
}

interface ContactValues {
  subject?: string;
  body?: string;
}

const CONTACT_FIELDS = ['subject', 'body'] as const;

/** 联系审核团队 (FR-MD-6, `contactModerators`): a subject of 2 to 100 and a message of 10 to 1000 characters. */
function ContactForm() {
  const [form] = Form.useForm<ContactValues>();
  const keys = useIntentKey();
  const qc = useQueryClient();
  const [submitting, setSubmitting] = useState(false);
  const [alert, setAlert] = useState<string | null>(null);
  const [sent, setSent] = useState<TicketView | null>(null);
  const inFlight = useRef(false);

  const onFinish = async (v: ContactValues) => {
    if (inFlight.current) return;
    inFlight.current = true;
    setAlert(null);
    setSubmitting(true);
    const body: ContactRequest = { subject: (v.subject ?? '').trim(), body: (v.body ?? '').trim() };
    try {
      const { data, error, response } = await api.POST('/api/v1/tickets/contact', {
        params: { header: { 'Idempotency-Key': keys.keyFor(body) } },
        body,
      });
      if (data) {
        keys.done();
        form.resetFields();
        setSent(data);
        void qc.invalidateQueries({ queryKey: MY_TICKETS_KEY });
        return;
      }
      setAlert(applyFieldErrors(form, toUiError(error, response), CONTACT_FIELDS));
    } catch {
      setAlert(networkError().message);
    } finally {
      inFlight.current = false;
      setSubmitting(false);
    }
  };

  return (
    <Card size="small" title="联系审核团队">
      <Form<ContactValues>
        form={form}
        layout="vertical"
        data-testid="contact-form"
        onFinish={(v) => void onFinish(v)}
        onValuesChange={() => {
          setAlert(null);
          setSent(null);
        }}
      >
        <Form.Item
          label="主题"
          name="subject"
          rules={[
            {
              validator: (_, v: string | undefined) =>
                check(lengthError(v, CONTACT_SUBJECT_MIN, CONTACT_SUBJECT_MAX, '主题')),
            },
          ]}
        >
          <Input maxLength={CONTACT_SUBJECT_MAX} placeholder="一句话说明你想问什么" />
        </Form.Item>
        <Form.Item
          label="内容"
          name="body"
          rules={[
            {
              validator: (_, v: string | undefined) =>
                check(lengthError(v, CONTACT_BODY_MIN, CONTACT_BODY_MAX, '内容')),
            },
          ]}
        >
          <Input.TextArea
            aria-label="内容"
            autoSize={{ minRows: 3 }}
            maxLength={CONTACT_BODY_MAX}
            showCount
            placeholder="至少 10 个字"
          />
        </Form.Item>
        {alert && (
          <Alert
            type="error"
            showIcon
            message={alert}
            data-testid="contact-alert"
            style={{ marginBottom: 16 }}
          />
        )}
        <Space direction="vertical">
          <Button type="primary" htmlType="submit" loading={submitting}>
            发送
          </Button>
          {sent && (
            <Typography.Text type="success" role="status" data-testid="contact-sent">
              {`已发送，编号 ${sent.id}，处理时限 ${formatTime(sent.due_at)}`}
            </Typography.Text>
          )}
        </Space>
      </Form>
    </Card>
  );
}

function check(message: string | null): Promise<void> {
  return message ? Promise.reject(new Error(message)) : Promise.resolve();
}
