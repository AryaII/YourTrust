import { useRef, useState, type CSSProperties } from 'react';
import {
  Alert,
  Button,
  Card,
  Input,
  List,
  Popconfirm,
  Space,
  Spin,
  Switch,
  Tabs,
  Tag,
  Typography,
} from 'antd';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useSearchParams } from 'react-router-dom';
import { api, session } from '../api/client';
import { errorText } from '../api/errors';
import { asUiError, unwrap } from '../api/query';
import type { components } from '../api/schema';
import { useSession } from '../auth/useSession';
import { QueryError, RefetchError } from '../components/QueryError';
import { DOMAIN_LABEL } from '../lib/claimLabels';
import {
  ELIGIBILITY_KEY,
  MSG_POSTPONED,
  REVIEWER_POSTPONED,
  conditionText,
  type EligibilityDetail,
} from '../lib/roleEligibility';
import {
  MSG_SKIP_DUPLICATE,
  MSG_SKIP_FULL,
  MSG_SKIP_INVALID,
  SKIP_MAX,
  normalizeSkipDomain,
} from '../lib/skipDomain';

type Settings = components['schemas']['Settings'];
type SettingsUpdate = components['schemas']['SettingsUpdate'];
type Reputation = components['schemas']['Reputation'];
type Role = 'reviewer' | 'arbitrator';

/** `auto_hint` is stored and has no effect in P0 (CI-C-007 (2)); the same words as the extension's switch. */
export const MSG_AUTO_HINT_NOTE =
  '当前版本只保存这个选项，暂不生效：插件只在你打开侧边栏时读取页面并查询，不会主动提示。';
export const RULES_TEXT =
  '共同规则：评审员和仲裁员都不能处理与自己有关的案件；遇到熟人可以申请回避；开通不会增加信誉分，信誉只来自核实结果。退出评审员时，仲裁员身份一并退出。';

const TABS = [
  { key: 'roles', label: '评审员与仲裁员' },
  { key: 'privacy', label: '插件隐私' },
] as const;
type TabKey = (typeof TABS)[number]['key'];

const SETTINGS_KEY = ['settings'] as const;

/** Read by a screen reader, not drawn: the words for ✓ and ✗. */
const VISUALLY_HIDDEN: CSSProperties = {
  position: 'absolute',
  width: 1,
  height: 1,
  overflow: 'hidden',
  clip: 'rect(0 0 0 0)',
  whiteSpace: 'nowrap',
};

/** The signed-in user now; a settings answer that arrives for another user is dropped (review finding 2). */
function currentUserId(): string | null {
  const s = session.getState();
  return s.status === 'user' ? s.user.id : null;
}

/** 「民生 82」: the user's best domain score, or null without any score. */
function bestScore(rep: readonly Reputation[] | undefined): string | null {
  const best = [...(rep ?? [])].sort((a, b) => b.score - a.score)[0];
  return best && best.score > 0 ? `${DOMAIN_LABEL[best.domain]} ${best.score}` : null;
}

/**
 * Route `/settings` (FR-AC-6, prototype `docs/prototype/Settings.dc.html`): two tabs, 「评审员与仲裁员」 (the two
 * switches) and 「插件隐私」 (the extension's privacy settings of the account, FR-PL-4). The tab is kept in `?tab=`.
 */
export default function SettingsPage() {
  const [params, setParams] = useSearchParams();
  const tab: TabKey = params.get('tab') === 'privacy' ? 'privacy' : 'roles';
  const settings = useQuery({
    queryKey: SETTINGS_KEY,
    queryFn: () => unwrap(api.GET('/api/v1/settings')),
  });

  return (
    <Space direction="vertical" size="middle" style={{ width: '100%' }}>
      <Typography.Title level={2} style={{ margin: 0 }}>
        设置
      </Typography.Title>
      <Tabs
        activeKey={tab}
        items={TABS.map((t) => ({ key: t.key, label: t.label }))}
        onChange={(k) => setParams(k === 'roles' ? {} : { tab: k }, { replace: true })}
      />
      {settings.isPending ? (
        <Spin />
      ) : settings.isLoadingError ? (
        <QueryError error={settings.error} onRetry={() => void settings.refetch()} />
      ) : (
        <>
          {/* CI-C-020: a failed refetch (after 保存) keeps the settings, with the bar above them. */}
          <RefetchError query={settings} />
          {tab === 'roles' ? <RolesTab settings={settings.data} /> : <PrivacyTab settings={settings.data} />}
        </>
      )}
    </Space>
  );
}

// ---- 评审员与仲裁员 ----

/**
 * The two switches. Whether the user qualifies is decided by the server. `getRoleEligibility` (CI-O-005) lists every
 * condition of each role with `met`, `required` and `current`: each gets ✓ or ✗ and its numbers, and a role with
 * `eligible=false` has its 「申请开通」 disabled with the gaps listed. While that read is pending or failed, the
 * conditions are the rules of PRD 3.7 with the user's best domain score and the button stays enabled. A refusal
 * (403 `FORBIDDEN`) still shows the server's message as is (CI-B-024 (1)).
 */
function RolesTab({ settings }: { settings: Settings }) {
  const qc = useQueryClient();
  const state = useSession();
  const user = state.status === 'user' ? state.user : null;
  const best = bestScore(user?.reputation);
  const [note, setNote] = useState<{ role: Role; text: string; error: boolean } | null>(null);
  const elig = useQuery({
    queryKey: [...ELIGIBILITY_KEY, user?.id ?? ''],
    enabled: user !== null,
    queryFn: () => unwrap(api.GET('/api/v1/settings/eligibility')),
  });
  const detail = (role: Role) => elig.data?.[role];

  const sw = useMutation({
    mutationFn: ({ role, enabled }: { role: Role; enabled: boolean }) =>
      unwrap(
        api.POST(role === 'reviewer' ? '/api/v1/settings/reviewer' : '/api/v1/settings/arbitrator', {
          body: { enabled },
        }),
      ),
    onMutate: () => {
      setNote(null);
      return { uid: currentUserId() };
    },
    onSuccess: (next, { role, enabled }, ctx) => {
      if (ctx?.uid !== currentUserId()) return; // the account changed meanwhile: not this user's settings
      const wasArbitrator = settings.is_arbitrator;
      qc.setQueryData(SETTINGS_KEY, next);
      setNote({
        role,
        error: false,
        text: switchedText(role, enabled, wasArbitrator && !next.is_arbitrator),
      });
    },
    onError: (e, { role }) => setNote({ role, error: true, text: errorText(asUiError(e)) }),
    // A switch changes the arbitrator's 「已开通评审员」, and a refusal may mean the conditions moved: read them again.
    onSettled: () => void qc.invalidateQueries({ queryKey: ELIGIBILITY_KEY }),
  });

  // Set synchronously: two clicks before the disabled button is drawn must send one request.
  const inFlight = useRef(false);
  const run = (role: Role, enabled: boolean) => {
    if (inFlight.current) return;
    inFlight.current = true;
    sw.mutate({ role, enabled }, { onSettled: () => (inFlight.current = false) });
  };
  const current = (role: Role) => (sw.isPending && sw.variables?.role === role ? sw.variables : null);

  return (
    <Space direction="vertical" size="middle" style={{ width: '100%' }}>
      <div
        data-testid="roles"
        data-eligibility={elig.status}
        style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(320px, 1fr))', gap: 16 }}
      >
        <RoleCard
          role="reviewer"
          title="评审员"
          on={settings.is_reviewer}
          intro="评审员对说法给出裁定：每个说法由 3 名评审员独立投票，理由公开署名。"
          conditions={[`至少一个领域信誉 ≥ 60${best ? `（你目前最高：${best}）` : '（你目前还没有信誉分）'}`]}
          detail={detail('reviewer')}
          postponed={REVIEWER_POSTPONED}
          offConfirm={settings.is_arbitrator ? '退出评审员时，仲裁员身份一并退出。确定退出吗？' : null}
          busy={current('reviewer') !== null}
          disabled={sw.isPending}
          note={note?.role === 'reviewer' ? note : null}
          onSwitch={(v) => run('reviewer', v)}
        />
        <RoleCard
          role="arbitrator"
          title="仲裁员"
          on={settings.is_arbitrator}
          intro="仲裁员处理悬赏验收争议：被随机指派，与双方无利益关系。AI 只整理证据，不参与裁决。"
          conditions={[
            `已开通评审员${settings.is_reviewer ? '' : '（请先开通）'}`,
            `至少一个领域信誉 ≥ 80${best ? `（你目前最高：${best}）` : ''}`,
            '已完成 5 次以上评审',
          ]}
          detail={detail('arbitrator')}
          postponed={[]}
          offConfirm={null}
          busy={current('arbitrator') !== null}
          disabled={sw.isPending}
          note={note?.role === 'arbitrator' ? note : null}
          onSwitch={(v) => run('arbitrator', v)}
        />
      </div>
      <Typography.Paragraph type="secondary" style={{ margin: 0 }}>
        {RULES_TEXT}
      </Typography.Paragraph>
    </Space>
  );
}

function switchedText(role: Role, enabled: boolean, arbitratorDropped: boolean): string {
  if (role === 'reviewer')
    return enabled
      ? '已开通评审员'
      : arbitratorDropped
        ? '已退出评审员（仲裁员身份一并退出）'
        : '已退出评审员';
  return enabled ? '已开通仲裁员，案件会随机指派给你' : '已退出仲裁员';
}

function RoleCard(props: {
  role: Role;
  title: string;
  on: boolean;
  intro: string;
  /** The PRD's conditions, shown while `detail` is absent (pending or failed read). */
  conditions: string[];
  /** The server's conditions with ✓/✗ (CI-O-005). */
  detail: EligibilityDetail | undefined;
  /** Conditions of the PRD that are postponed: grey, no ✓/✗ (`docs/deferred.md` row 46). */
  postponed: readonly string[];
  /** Asked before switching off, when switching off has a side effect. */
  offConfirm: string | null;
  busy: boolean;
  disabled: boolean;
  note: { text: string; error: boolean } | null;
  onSwitch: (enabled: boolean) => void;
}) {
  const { role, title, on, note, detail } = props;
  // Switching on is offered only when the server says every condition is met (it still decides on the request).
  const gaps = !on && detail && !detail.eligible ? detail.conditions.filter((c) => !c.met) : [];
  const off = (
    <Button
      autoInsertSpace={false}
      danger
      loading={props.busy}
      disabled={props.disabled}
      onClick={props.offConfirm ? undefined : () => props.onSwitch(false)}
    >
      退出
    </Button>
  );
  return (
    <Card
      data-testid={`role-${role}`}
      title={
        <Space>
          {title}
          <Tag color={on ? 'blue' : undefined}>{on ? '已开通' : '未开通'}</Tag>
        </Space>
      }
    >
      <Space direction="vertical" size="small" style={{ width: '100%' }}>
        <Typography.Text>{props.intro}</Typography.Text>
        <Typography.Text strong>申请条件</Typography.Text>
        <ul
          style={{ margin: 0, paddingLeft: detail ? 0 : 20, listStyle: detail ? 'none' : undefined }}
          data-testid={`role-${role}-conditions`}
        >
          {detail
            ? detail.conditions.map((c, i) => (
                <li
                  key={`${c.requirement}-${i}`}
                  data-testid="role-condition"
                  data-met={c.met ? 'true' : 'false'}
                >
                  <Typography.Text type={c.met ? 'success' : 'danger'}>
                    <span aria-hidden="true">{c.met ? '✓' : '✗'}</span>
                    <span style={VISUALLY_HIDDEN}>{c.met ? '已满足：' : '未满足：'}</span>
                  </Typography.Text>{' '}
                  <Typography.Text>{conditionText(c)}</Typography.Text>
                </li>
              ))
            : props.conditions.map((c) => (
                <li key={c}>
                  <Typography.Text>{c}</Typography.Text>
                </li>
              ))}
          {props.postponed.map((p) => (
            <li key={p} data-testid="role-condition-postponed">
              <Typography.Text type="secondary">
                {p}（{MSG_POSTPONED}）
              </Typography.Text>
            </li>
          ))}
        </ul>
        <Space wrap>
          {!on ? (
            <Button
              type="primary"
              loading={props.busy}
              disabled={props.disabled || gaps.length > 0}
              aria-describedby={gaps.length > 0 ? `role-${role}-gaps` : undefined}
              onClick={() => props.onSwitch(true)}
            >
              申请开通
            </Button>
          ) : props.offConfirm ? (
            <Popconfirm
              title={props.offConfirm}
              okText="退出"
              okButtonProps={{ autoInsertSpace: false }}
              cancelText="取消"
              onConfirm={() => props.onSwitch(false)}
            >
              {off}
            </Popconfirm>
          ) : (
            off
          )}
        </Space>
        {gaps.length > 0 && (
          <Typography.Text type="secondary" id={`role-${role}-gaps`} data-testid={`role-${role}-gaps`}>
            暂不满足：{gaps.map(conditionText).join('；')}
          </Typography.Text>
        )}
        {note &&
          (note.error ? (
            <Alert type="error" showIcon message={note.text} data-testid={`role-${role}-error`} />
          ) : (
            <Typography.Text type="success" role="status">
              {note.text}
            </Typography.Text>
          ))}
      </Space>
    </Card>
  );
}

// ---- 插件隐私 ----

/**
 * The extension's privacy settings stored in the account (FR-PL-4): full-URL lookup, automatic hints, the skip list.
 * Only the changed field is sent (CI-C-007 (3)); the list is sent as a whole. The server's answer is what is shown.
 */
function PrivacyTab({ settings }: { settings: Settings }) {
  const qc = useQueryClient();
  const [input, setInput] = useState('');
  const [inputError, setInputError] = useState<string | null>(null);
  const [saved, setSaved] = useState<string | null>(null);

  const save = useMutation({
    /** `done`: the line shown after success. */
    mutationFn: ({ body }: { body: SettingsUpdate; done?: string }) =>
      unwrap(api.PUT('/api/v1/settings', { body })),
    onMutate: () => {
      setSaved(null);
      return { uid: currentUserId() };
    },
    onSuccess: (next, { done }, ctx) => {
      if (ctx?.uid !== currentUserId()) return; // the account changed meanwhile: not this user's settings
      qc.setQueryData(SETTINGS_KEY, next);
      setSaved(done ?? '已保存');
    },
  });
  const busy = save.isPending;
  const list = settings.skip_domains;
  /**
   * One save at a time, set synchronously: the list is sent whole, so a second save sent before the first answer
   * (Enter twice, a switch while adding) would be built on the old list and drop the first change.
   */
  const inFlight = useRef(false);
  const send = (vars: { body: SettingsUpdate; done?: string }, onDone?: () => void) => {
    if (inFlight.current) return;
    inFlight.current = true;
    save.mutate(vars, {
      onSuccess: () => onDone?.(),
      onSettled: () => (inFlight.current = false),
    });
  };

  function add() {
    if (inFlight.current) return;
    setInputError(null);
    if (list.length >= SKIP_MAX) return setInputError(MSG_SKIP_FULL);
    const d = normalizeSkipDomain(input);
    if (!d) return setInputError(MSG_SKIP_INVALID);
    if (list.includes(d)) return setInputError(MSG_SKIP_DUPLICATE);
    send({ body: { skip_domains: [...list, d] }, done: '已加入不查询名单' }, () => setInput(''));
  }

  return (
    <div style={{ display: 'flex', flexWrap: 'wrap', gap: 16, alignItems: 'flex-start' }}>
      <Card title="浏览器插件：隐私与偏好" style={{ flex: '2 1 480px' }}>
        <Space direction="vertical" size="middle" style={{ width: '100%' }}>
          {save.isError && <Alert type="error" showIcon message={errorText(asUiError(save.error))} />}
          <SwitchRow
            label="查询网页完整地址"
            checked={settings.full_url_lookup}
            busy={busy}
            onChange={(v) => send({ body: { full_url_lookup: v } })}
            help="默认开启。只用来匹配已有说法。关闭后只发送网站域名的哈希，不发送完整网址；只能按标题和正文片段查到相关说法，也不能用「就是这条」关联当前网址。"
          />
          <SwitchRow
            label="浏览时自动提示"
            checked={settings.auto_hint}
            busy={busy}
            onChange={(v) => send({ body: { auto_hint: v } })}
            help={MSG_AUTO_HINT_NOTE}
          />
          <div>
            <Typography.Text strong>
              不查询这些网站（{list.length}/{SKIP_MAX}）
            </Typography.Text>
            <Typography.Paragraph type="secondary" style={{ margin: '4px 0 8px' }}>
              名单里的网站（含其子域名）打开插件侧边栏时不读取页面、不发起查询。
            </Typography.Paragraph>
            <List
              size="small"
              bordered
              dataSource={list}
              locale={{ emptyText: '名单为空，所有网站都会查询' }}
              renderItem={(d) => (
                <List.Item
                  actions={[
                    <Button
                      key="rm"
                      type="link"
                      size="small"
                      aria-label={`移除 ${d}`}
                      disabled={busy}
                      onClick={() =>
                        send({
                          body: { skip_domains: list.filter((x) => x !== d) },
                          done: '已移出名单',
                        })
                      }
                    >
                      移除
                    </Button>,
                  ]}
                >
                  <Typography.Text>{d}</Typography.Text>
                </List.Item>
              )}
            />
            <Space.Compact style={{ width: '100%', marginTop: 8 }}>
              <Input
                aria-label="添加不查询的网站"
                placeholder="例如：mail.example.com"
                value={input}
                maxLength={2048}
                onChange={(e) => {
                  setInput(e.target.value);
                  setInputError(null);
                }}
                onPressEnter={add}
              />
              <Button autoInsertSpace={false} onClick={add} loading={busy}>
                添加
              </Button>
            </Space.Compact>
            {inputError && (
              <Typography.Text type="danger" role="alert">
                {inputError}
              </Typography.Text>
            )}
          </div>
          {saved && (
            <Typography.Text type="success" role="status">
              {saved}
            </Typography.Text>
          )}
        </Space>
      </Card>
      <Card size="small" style={{ flex: '1 1 240px' }}>
        <Typography.Paragraph type="secondary" style={{ margin: 0 }}>
          这些设置保存在你的账号中：插件登录同一账号后按这里的设置查询，在插件里改动也会同步到这里。查询记录只保存在插件所在的浏览器里，请在插件的「设置」中清除。
        </Typography.Paragraph>
      </Card>
    </div>
  );
}

function SwitchRow(props: {
  label: string;
  checked: boolean;
  busy: boolean;
  help: string;
  onChange: (v: boolean) => void;
}) {
  return (
    <div>
      <Space style={{ width: '100%', justifyContent: 'space-between' }}>
        <Typography.Text strong>{props.label}</Typography.Text>
        <Switch
          aria-label={props.label}
          checked={props.checked}
          loading={props.busy}
          onChange={props.onChange}
        />
      </Space>
      <Typography.Paragraph type="secondary" style={{ margin: '4px 0 0' }}>
        {props.help}
      </Typography.Paragraph>
    </div>
  );
}
