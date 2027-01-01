import { useState, type ReactNode } from 'react';
import {
  Alert,
  Button,
  Col,
  Empty,
  Popconfirm,
  Row,
  Select,
  Space,
  Spin,
  Tag,
  Typography,
  theme,
} from 'antd';
import { useQuery } from '@tanstack/react-query';
import { Link, useNavigate, useSearchParams } from 'react-router-dom';
import { api, session } from '../api/client';
import { unwrap } from '../api/query';
import type { components } from '../api/schema';
import { useRequireLogin, useSession } from '../auth/useSession';
import { QueryError, RefetchError } from '../components/QueryError';
import { useBountyAction } from '../components/bounty/useBountyAction';
import {
  BOUNTY_STATUS_COLOR,
  BOUNTY_STATUS_LABEL,
  HALL_OTHER_STATUSES,
  HALL_STATUS_CHIPS,
  cardTitle,
  hallRuleText,
  hallTimeText,
  type BountyStatus,
} from '../lib/bountyLabels';
import { DOMAIN_LABEL, type Domain } from '../lib/claimLabels';
import { pageParam } from '../lib/claimRules';
import { formatTime } from '../lib/time';

type BountySummary = components['schemas']['BountySummary'];

const PAGE_SIZE = 20;
/** `?status=all` lists every state; no `status` means the default, 「待接单」 only (spec 13.4 悬赏广场). */
const ALL = 'all';

export const TAKEN_TEXT = '已接单，请在截止前提交证据';
export const AI_ONLY_TEXT = '这条悬赏由 UTrust AI 接单，真人不能接';
export const FILTER_EMPTY_TEXT = '没有符合条件的悬赏。换一个状态、领域或核实方式试试。';

type Mode = BountySummary['mode'];
/** 核实方式 (CI-C-011 (1)): `?mode=` sends `mode`; 不限 sends nothing. */
const MODE_LABEL: Record<Mode, string> = { human: '真人核实', ai: 'UTrust AI' };
type Sort = 'reward_desc' | 'deadline_asc';
/**
 * 排序 (CI-C-011 (2)): one button that steps through the orders. The page opens in the server's default order
 * (newest first) and sends no `sort`; `?sort=` holds the other two.
 */
const SORT_LABEL: Record<'newest' | Sort, string> = {
  newest: '最新发布',
  reward_desc: '赏金从高到低',
  deadline_asc: '截止时间最近',
};
const NEXT_SORT: Record<'newest' | Sort, Sort | undefined> = {
  newest: 'reward_desc',
  reward_desc: 'deadline_asc',
  deadline_asc: undefined,
};

/** Own keys only: `?status=toString` must not pass through the prototype chain. */
const own = (o: object, k: string) => Object.prototype.hasOwnProperty.call(o, k);
function isStatus(s: string | null): s is BountyStatus {
  return s !== null && own(BOUNTY_STATUS_LABEL, s);
}
function isDomain(s: string | null): s is Domain {
  return s !== null && own(DOMAIN_LABEL, s);
}
function isMode(s: string | null): s is Mode {
  return s !== null && own(MODE_LABEL, s);
}
function isSort(s: string | null): s is Sort {
  return s === 'reward_desc' || s === 'deadline_asc';
}

/** The answer to a click on one row: shown under the row, or above the list once the row has left it. */
interface Note {
  title: string;
  text: string;
  /** Taken by this user: the row's button becomes 「去提交证据」. */
  taken: boolean;
}

function NoteText({ note }: { note: Note }) {
  return (
    <Typography.Text
      role={note.taken ? 'status' : 'alert'}
      strong
      type={note.taken ? 'success' : 'danger'}
      data-testid="bounty-note"
    >
      {note.text}
    </Typography.Text>
  );
}

/**
 * One row (prototype `Plaza.dc.html`; spec 13.4 悬赏卡片): claim title (cut at 40 characters) as the link to the
 * bounty, the state, domain, time left and poster, who verifies and the reputation it needs, the reward, and one
 * button:
 * - 待接单 and 真人核实: 「接单」 (FR-BT-3), after a confirm, through `takeBounty`. The server decides: it answers
 *   E49 to E51, E59, E60, `TAKER_EXCLUDED`, `CANNOT_TAKE_OWN_BOUNTY` with its message, shown under the row; the
 *   row has no `allowed_actions`, so nothing is guessed in the client (CI-A-012 (2)). A guest gets the login
 *   prompt (trigger `bounty_take`, CI-C-011 (6)) and nothing is sent. An answer that arrives after a sign-out or an account switch is dropped.
 * - 待接单 and UTrust AI: 「AI 自动处理」, which says that a person cannot take it (E60) without a request.
 * - otherwise 「查看详情」; after this user took it, 「去提交证据」.
 * Opening a bounty asks a guest to log in (the detail route is login only, trigger `bounty_detail`).
 */
function HallRow({
  b,
  nowMs,
  note,
  onNote,
}: {
  b: BountySummary;
  nowMs: number;
  note: Note | undefined;
  onNote: (owner: string | null, note: Note) => void;
}) {
  const { token } = theme.useToken();
  const navigate = useNavigate();
  const guard = useRequireLogin();
  const { status } = useSession();
  const { run, busy } = useBountyAction(b.id);
  const domain = DOMAIN_LABEL[b.claim.domain] ?? b.claim.domain;
  const time = hallTimeText(b.status, b.deadline, nowMs);
  const open = () => navigate(`/bounties/${b.id}`);

  const take = async () => {
    const sentBy = session.getState().user?.id ?? null;
    const r = await run({ kind: 'take' });
    // `onNote` drops the answer when the signed-in user is no longer the one who sent it.
    if (r.ok) onNote(sentBy, { title: b.claim.title, text: TAKEN_TEXT, taken: true });
    else if (r.failure.text) onNote(sentBy, { title: b.claim.title, text: r.failure.text, taken: false });
  };

  const outline = { width: 132 } as const;
  let button: ReactNode;
  if (note?.taken) {
    button = (
      <Button type="primary" style={outline} onClick={open}>
        去提交证据
      </Button>
    );
  } else if (b.status === 'open' && b.mode === 'human') {
    button =
      status === 'user' ? (
        <Popconfirm
          title="接单后请在截止时间前提交证据，确定接单？"
          okText="确定"
          cancelText="再想想"
          disabled={busy !== null}
          onConfirm={() => void take()}
        >
          <Button type="primary" style={outline} loading={busy === 'take'}>
            接单
          </Button>
        </Popconfirm>
      ) : (
        <Button type="primary" style={outline} onClick={() => guard('bounty_take', () => {})}>
          接单
        </Button>
      );
  } else if (b.status === 'open' && b.mode === 'ai') {
    button = (
      <Button
        style={outline}
        onClick={() =>
          onNote(session.getState().user?.id ?? null, {
            title: b.claim.title,
            text: AI_ONLY_TEXT,
            taken: false,
          })
        }
      >
        AI 自动处理
      </Button>
    );
  } else {
    button = (
      <Button style={outline} onClick={open}>
        查看详情
      </Button>
    );
  }

  return (
    <article
      data-testid="bounty-card"
      style={{
        padding: '14px 0',
        borderBottom: `1px solid ${token.colorBorderSecondary}`,
        display: 'flex',
        gap: 20,
        alignItems: 'center',
      }}
    >
      <div style={{ flex: 1, minWidth: 0, display: 'flex', flexDirection: 'column', gap: 4 }}>
        <Link
          to={`/bounties/${b.id}`}
          title={b.claim.title}
          style={{ fontSize: 17, fontWeight: 700, color: token.colorText }}
        >
          {cardTitle(b.claim.title)}
        </Link>
        <Space wrap size={[10, 4]}>
          <Tag color={BOUNTY_STATUS_COLOR[b.status]} style={{ fontWeight: 700, marginInlineEnd: 0 }}>
            {BOUNTY_STATUS_LABEL[b.status]}
          </Tag>
          <Typography.Text type="secondary" data-testid="bounty-meta">
            {[domain, time, `发起人 ${b.poster.nickname}`].filter(Boolean).join(' · ')}
          </Typography.Text>
        </Space>
        <Typography.Text type="secondary" data-testid="bounty-rule">
          {hallRuleText(b.mode, b.min_reputation, domain)}
          {` · 截止 ${formatTime(b.deadline)}`}
        </Typography.Text>
        {note && <NoteText note={note} />}
      </div>
      <div style={{ flex: 'none', display: 'flex', flexDirection: 'column', gap: 6, alignItems: 'flex-end' }}>
        <Typography.Text strong style={{ fontSize: 20 }} data-testid="bounty-reward">
          {b.reward} 积分
        </Typography.Text>
        {button}
      </div>
    </article>
  );
}

/**
 * 我的核实信誉: the signed-in user's domains with a score, highest first (`UserMe.reputation`, read at sign-in).
 * A guest sees no reputation (FR-AC-8), only the rule.
 */
function ReputationBox() {
  const { token } = theme.useToken();
  const { status, user } = useSession();
  const scored = (user?.reputation ?? []).filter((r) => r.score > 0).sort((a, b) => b.score - a.score);
  return (
    <section
      data-testid="hall-reputation"
      style={{
        background: token.colorFillAlter,
        borderRadius: 10,
        padding: 16,
        display: 'flex',
        flexDirection: 'column',
        gap: 6,
      }}
    >
      <Typography.Text strong>我的核实信誉</Typography.Text>
      {status === 'user' ? (
        <Typography.Text>
          {scored.length
            ? scored.map((r) => `${DOMAIN_LABEL[r.domain] ?? r.domain} ${r.score}`).join(' · ')
            : '还没有领域信誉'}
        </Typography.Text>
      ) : (
        <Typography.Text>登录后查看你的领域信誉</Typography.Text>
      )}
      <Typography.Text type="secondary">接单要达到悬赏要求的领域信誉，信誉不能购买。</Typography.Text>
    </section>
  );
}

/** 接单规则 (FR-BT-3, FR-BT-4, FR-BT-5, E60). */
function RulesBox() {
  const { token } = theme.useToken();
  return (
    <section
      data-testid="hall-rules"
      style={{
        border: `1px solid ${token.colorBorder}`,
        borderRadius: 10,
        padding: 16,
        display: 'flex',
        flexDirection: 'column',
        gap: 6,
      }}
    >
      <Typography.Text strong>接单规则</Typography.Text>
      <span>接单后要在截止前提交证据。</span>
      <span>AI 初审最多退回 2 次，之后重新开放接单。</span>
      <span>截止没人接或没交证据，赏金自动退还发起人（发布费不退）。</span>
      <span>选“UTrust AI”的悬赏由 AI 账号处理，真人不能接。</span>
    </section>
  );
}

/**
 * Route `/bounties`, 悬赏广场 (FR-BT-1 hall, readable by guests: FR-AC-8), laid out as the prototype
 * `Plaza.dc.html`. By default only 「待接单」 (spec 13.4), in the server's order (newest first), 20 per page;
 * state chips 全部 / 待接单 / 进行中 / 待验收 / 已完成, a 「其他状态」 picker for the rest, the domain, the
 * 核实方式 chips 不限 / 真人核实 / UTrust AI (`mode`) and the 排序 button (`sort`, CI-C-011 (1)(2)). Filters, order
 * and page live in the address (`?status=`, `?domain=`, `?mode=`, `?sort=`, `?page=`); every change goes back to
 * page 1. No bounty at all → 「暂无悬赏」 and the publish entry; none under a filter → 「没有符合条件的悬赏……」
 * (the order is not a filter). A guest's publish click opens the login prompt (trigger `bounty`).
 *
 * Not shown until FR-BT-8 (CI-C-011 (3)): the poster's service rating.
 */
export default function BountyHallPage() {
  const [params, setParams] = useSearchParams();
  const navigate = useNavigate();
  const guard = useRequireLogin();
  const { user } = useSession();
  const owner = user?.id ?? null;

  const rawStatus = params.get('status');
  const status: BountyStatus | undefined =
    rawStatus === ALL ? undefined : isStatus(rawStatus) ? rawStatus : 'open';
  const domain = isDomain(params.get('domain')) ? (params.get('domain') as Domain) : undefined;
  const mode = isMode(params.get('mode')) ? (params.get('mode') as Mode) : undefined;
  const sort = isSort(params.get('sort')) ? (params.get('sort') as Sort) : undefined;
  const page = pageParam(params.get('page'));
  const view = `${status ?? ALL}|${domain ?? ''}|${mode ?? ''}|${sort ?? ''}|${page}`;

  // Notes belong to one user and one view (state, domain, mode, order, page): a sign-out, an account switch, another filter or
  // another page clears them, so an old answer never hangs over a different list.
  const [notes, setNotes] = useState<{ owner: string | null; view: string; byId: Record<string, Note> }>({
    owner,
    view,
    byId: {},
  });
  if (notes.owner !== owner || notes.view !== view) setNotes({ owner, view, byId: {} });
  const byId = notes.owner === owner && notes.view === view ? notes.byId : {};
  const onNote = (by: string | null, id: string, note: Note) =>
    setNotes((prev) => {
      // An answer for a user who is no longer signed in is dropped.
      if (by !== (session.getState().user?.id ?? null) || prev.owner !== by) return prev;
      return { ...prev, byId: { ...prev.byId, [id]: note } };
    });

  const q = useQuery({
    queryKey: ['bounties', 'hall', status ?? ALL, domain ?? '', mode ?? '', sort ?? '', page],
    queryFn: () =>
      unwrap(
        api.GET('/api/v1/bounties', {
          params: {
            query: {
              ...(status ? { status } : {}),
              ...(domain ? { domain } : {}),
              ...(mode ? { mode } : {}),
              ...(sort ? { sort } : {}),
              page,
              page_size: PAGE_SIZE,
            },
          },
        }),
      ),
  });

  const update = (next: {
    status?: string;
    domain?: string;
    mode?: string;
    sort?: string;
    page?: number;
  }) => {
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
  const chosen = status ?? ALL;
  const chip = (value: string, label: string) => (
    <Button
      key={value}
      type={chosen === value ? 'primary' : 'default'}
      aria-pressed={chosen === value}
      onClick={() => update({ status: value })}
    >
      {label}
    </Button>
  );
  const modeChip = (value: Mode | undefined, text: string) => (
    <Button
      key={value ?? ''}
      type={mode === value ? 'primary' : 'default'}
      aria-pressed={mode === value}
      onClick={() => update({ mode: value ?? '' })}
    >
      {text}
    </Button>
  );
  const label = (text: string) => <span style={{ width: 72, flex: 'none', fontWeight: 700 }}>{text}</span>;
  const nowMs = Date.now();

  let list: ReactNode;
  if (q.isPending) list = <Spin />;
  else if (q.isLoadingError) list = <QueryError error={q.error} onRetry={() => void q.refetch()} />;
  else {
    const shown = new Set(q.data.items.map((b) => b.id));
    // A row the user acted on can leave the list when it is read again (taken under 「待接单」, or E49).
    const gone = Object.entries(byId).filter(([id]) => !shown.has(id));
    const banner = gone.map(([id, n]) => (
      <Alert
        key={id}
        type={n.taken ? 'success' : 'error'}
        role={n.taken ? 'status' : 'alert'}
        data-testid="bounty-note"
        message={`「${cardTitle(n.title)}」${n.text}`}
        action={
          n.taken ? (
            <Button size="small" type="primary" onClick={() => navigate(`/bounties/${id}`)}>
              去提交证据
            </Button>
          ) : undefined
        }
        style={{ marginBottom: 12 }}
      />
    ));
    if (q.data.items.length === 0 && page === 1) {
      const unfiltered = !domain && !mode && (status === undefined || status === 'open');
      list = (
        <>
          {banner}
          {unfiltered ? (
            <Empty description="暂无悬赏">
              <Button type="primary" onClick={publish}>
                发起悬赏
              </Button>
            </Empty>
          ) : (
            <Typography.Paragraph type="secondary" style={{ padding: '20px 0' }}>
              {FILTER_EMPTY_TEXT}
            </Typography.Paragraph>
          )}
        </>
      );
    } else {
      list = (
        <>
          {banner}
          {q.data.items.map((b) => (
            <HallRow
              key={b.id}
              b={b}
              nowMs={nowMs}
              note={byId[b.id]}
              onNote={(by, n) => onNote(by, b.id, n)}
            />
          ))}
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
      );
    }
  }

  return (
    <Space direction="vertical" size={12} style={{ width: '100%' }}>
      <Typography.Title level={1} style={{ margin: 0, fontSize: 28 }}>
        悬赏广场
      </Typography.Title>
      <div
        style={{ display: 'flex', gap: 8, alignItems: 'center', flexWrap: 'wrap' }}
        data-testid="status-chips"
      >
        {label('状态')}
        {chip(ALL, '全部')}
        {HALL_STATUS_CHIPS.map((s) => chip(s, BOUNTY_STATUS_LABEL[s]))}
        <Select
          aria-label="其他状态"
          placeholder="其他状态"
          style={{ width: 140 }}
          value={status && HALL_OTHER_STATUSES.includes(status) ? status : undefined}
          onChange={(v: string) => update({ status: v })}
          options={HALL_OTHER_STATUSES.map((s) => ({ value: s, label: BOUNTY_STATUS_LABEL[s] }))}
        />
      </div>
      <div
        style={{ display: 'flex', gap: 8, alignItems: 'center', flexWrap: 'wrap' }}
        data-testid="mode-chips"
      >
        {label('核实方式')}
        {modeChip(undefined, '不限')}
        {(Object.keys(MODE_LABEL) as Mode[]).map((m) => modeChip(m, MODE_LABEL[m]))}
        <span style={{ flex: 1 }} />
        <Button data-testid="sort-button" onClick={() => update({ sort: NEXT_SORT[sort ?? 'newest'] ?? '' })}>
          排序：{SORT_LABEL[sort ?? 'newest']}
        </Button>
      </div>
      <div style={{ display: 'flex', gap: 8, alignItems: 'center' }}>
        {label('领域')}
        <Select
          aria-label="领域"
          style={{ width: 140 }}
          value={domain ?? ''}
          onChange={(v: string) => update({ domain: v })}
          options={[
            { value: '', label: '不限' },
            ...(Object.keys(DOMAIN_LABEL) as Domain[]).map((d) => ({ value: d, label: DOMAIN_LABEL[d] })),
          ]}
        />
      </div>
      <Row gutter={[48, 20]} style={{ marginTop: 4 }}>
        <Col xs={24} lg={16} style={{ minWidth: 0 }} data-testid="hall-list">
          {/* CI-C-020: a failed refetch (after 接单) keeps the rows, with the bar above them. */}
          <RefetchError query={q} />
          {list}
        </Col>
        <Col xs={24} lg={8}>
          <Space direction="vertical" size={20} style={{ width: '100%' }}>
            <ReputationBox />
            <RulesBox />
            <Button
              type="primary"
              size="large"
              block
              onClick={publish}
              style={{ height: 48, fontWeight: 700 }}
            >
              发起悬赏
            </Button>
          </Space>
        </Col>
      </Row>
    </Space>
  );
}
