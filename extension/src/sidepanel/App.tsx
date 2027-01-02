import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from 'react';
import { Alert, Button, ConfigProvider, Space, Spin, Typography } from 'antd';
import zhCN from 'antd/locale/zh_CN';
import { errorText, type UiError } from '../api/http';
import type { LookupCandidate, LookupResponse } from '../api/types';
import type { SessionState } from '../auth/session';
import { getAnonId, onAnonIdReplaced, resetAnonId, type LoginTrigger } from '../lib/telemetry';
import {
  LOOKUP_TIMEOUT_MS,
  MSG_SIMILAR_UNAVAILABLE,
  MSG_UNAVAILABLE,
  MSG_UNSUPPORTED,
  cachedLookup,
  clearLookupRecords,
  forgetLookup,
  pageHost,
  prepareLookup,
  runLookup,
  storeLookup,
} from '../lookup/lookup';
import { judgeRequest, runJudge } from '../lookup/judge';
import { isSkipped, type PrivacySettings } from '../settings/privacy';
import { theme } from '../shared/theme';
import { CandidateList, MatchedList, type BindState } from './ClaimList';
import type { CardLoginTrigger } from './MatchedClaim';
import { CreateClaimForm } from './CreateClaimForm';
import { JudgeBox, type JudgeState } from './JudgeBox';
import { SkippedPageError, UnsupportedPageError, type PanelDeps } from './deps';
import { LoginDialog } from './LoginDialog';
import { SettingsDrawer } from './SettingsDrawer';

/** 13.1: exact hits show at most 3 claims, the first one open. */
export const EXACT_SHOWN = 3;

/** E11, the title of the prototype's 未查询 state. */
export const MSG_SKIPPED = '这个网站在你的不查询名单里';
const BIND_BLOCKED = {
  too_long: '网址过长，无法关联', // E24
  setting: '已关闭完整网址查询，无法关联', // E12
  skipped: '当前网站在不查询名单中，无法关联', // E11
} as const;
/** The same reasons, for the source line of the create form. */
const SOURCE_WITHHELD: Record<keyof typeof BIND_BLOCKED, string> = {
  too_long: '网址过长',
  setting: '已关闭完整网址查询',
  skipped: '当前网站在不查询名单中',
};

type Phase =
  | { kind: 'reading' }
  | { kind: 'unsupported' } // E23
  | { kind: 'skipped'; host: string | null } // E11
  | { kind: 'readError' }
  | { kind: 'loading' }
  | { kind: 'error' } // E13
  | {
      kind: 'done';
      data: LookupResponse;
      bindUrl: string | null;
      withheld: 'too_long' | 'setting' | null;
      host: string;
      title: string;
      /** The snippet the lookup sent; the AI judge sends the same title and snippet (FR-PL-6). */
      snippet: string;
      tabId?: number;
      key: string;
    };

export default function App({ deps }: { deps: PanelDeps }) {
  const { session, api, telemetry } = deps;
  const auth = useSyncExternalStore(session.subscribe, session.getState);
  const privacy = useSyncExternalStore(deps.settings.subscribe, deps.settings.getState);
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [phase, setPhase] = useState<Phase>({ kind: 'reading' });
  const [binds, setBinds] = useState<Record<string, BindState>>({});
  const [judge, setJudge] = useState<JudgeState>({ kind: 'idle' });
  /** Bumped by every lookup and every judge request: an answer for an older one is dropped. */
  const judgeSeq = useRef(0);
  const judgeStarting = useRef(false);
  const [login, setLogin] = useState<{ open: boolean; prompted: boolean }>({ open: false, prompted: false });
  const [anonShort, setAnonShort] = useState('');
  const [unskipError, setUnskipError] = useState<UiError | null>(null);
  const started = useRef(false);
  const opened = useRef(false);

  const prompt = useCallback(
    (trigger: LoginTrigger) => {
      telemetry.track({ name: 'login_prompted', props: { trigger } });
      setLogin({ open: true, prompted: true });
    },
    [telemetry],
  );

  const run = useCallback(async () => {
    const started = performance.now();
    setPhase({ kind: 'reading' });
    setBinds({});
    judgeSeq.current += 1;
    setJudge({ kind: 'idle' });
    // FR-PL-4: the settings decide what is read and sent. A signed-in user's account settings are read first (at most
    // SETTINGS_WAIT_MS, then the local copy); that wait counts against the 3-second limit (E13).
    const privacy = await deps.settings.resolve();
    if (!privacy) {
      setPhase({ kind: 'error' }); // E13: the settings could not be read, so nothing is read or sent
      return;
    }
    let tab;
    let skippedHost: string | null = null;
    try {
      tab = await deps.read((url) => {
        const ph = pageHost(url);
        const skip = ph !== null && isSkipped(ph.host, privacy.skip_domains);
        if (skip) skippedHost = ph.host; // the tab's address only, to name the entry; the page is not read
        return skip;
      });
    } catch (e) {
      if (e instanceof SkippedPageError) {
        setPhase({ kind: 'skipped', host: skippedHost }); // E11: not read, no request, no lookup event
        return;
      }
      setPhase({ kind: e instanceof UnsupportedPageError ? 'unsupported' : 'readError' });
      return;
    }
    const prep = await prepareLookup(tab.page, privacy);
    if (!prep.ok) {
      // E23 / E11: no request and no lookup event
      setPhase(
        prep.reason === 'skipped'
          ? { kind: 'skipped', host: pageHost(tab.page.url)?.host ?? null }
          : { kind: 'unsupported' },
      );
      return;
    }
    if (!opened.current) {
      opened.current = true; // 「重新查询」 is not another opening (review 8)
      telemetry.track({ name: 'panel_opened', props: { domain_hash: prep.request.domain_hash } });
    }
    const done = (data: LookupResponse) =>
      setPhase({
        kind: 'done',
        data,
        bindUrl: prep.bindUrl,
        withheld: prep.withheld,
        host: prep.host,
        title: prep.request.title ?? '',
        snippet: prep.request.snippet ?? '',
        tabId: tab.tabId,
        key: prep.key,
      });
    const cached = await cachedLookup(deps.cache, tab.tabId, prep.key);
    if (cached) {
      done(cached);
      return;
    }
    setPhase({ kind: 'loading' });
    // `session.fetch` restores a stored session (CI-044) inside the 3-second limit of runLookup, so a refresh that
    // hangs is E13 too (review 1).
    const r = await runLookup(
      api,
      prep.request,
      undefined,
      LOOKUP_TIMEOUT_MS - (performance.now() - started),
    );
    if ('error' in r) {
      setPhase({ kind: 'error' });
      return;
    }
    await storeLookup(deps.cache, tab.tabId, prep.key, r.data);
    telemetry.track({
      name: 'lookup_result',
      props: {
        result_type: r.data.result_type,
        candidate_count: r.data.candidates.length,
        ...(r.data.result_type === 'exact' && r.data.exact[0] ? { claim_id: r.data.exact[0].id } : {}),
        latency_ms: r.latencyMs,
      },
    });
    done(r.data);
  }, [api, deps, session, telemetry]);

  useEffect(() => {
    if (started.current) return; // StrictMode mounts twice; the lookup runs once per opening
    started.current = true;
    void session.init();
    void run();
  }, [run, session]);

  useEffect(() => session.onLoginRequired(() => prompt('other')), [session, prompt]);

  // 13.1: on sign-in the account settings replace the local ones.
  useEffect(() => {
    if (auth.status === 'user') void deps.settings.pull().catch(() => false);
  }, [auth.status, auth.user?.id, deps.settings]);

  // FR-PL-6: the AI's answer belongs to the user who asked. When that user signs out or another account signs in,
  // the hint goes (and a confirm is no longer `via: ai`); an answer still on its way is dropped.
  const judgeUser = auth.status === 'user' ? auth.user.id : null;
  const judgeAsker = useRef<string | null>(null);
  useEffect(() => {
    const before = judgeAsker.current;
    judgeAsker.current = judgeUser;
    if (before === null || before === judgeUser) return;
    judgeSeq.current += 1;
    setJudge({ kind: 'idle' });
  }, [judgeUser]);

  // E11: once the current site is on the skip list, its result leaves the screen and nothing more is offered for it
  // (review 7a).
  useEffect(() => {
    if (phase.kind === 'done' && isSkipped(phase.host, privacy.skip_domains)) {
      judgeSeq.current += 1; // an AI answer still on its way belongs to the result that left (review 6)
      setJudge({ kind: 'idle' });
      setPhase({ kind: 'skipped', host: phase.host });
    }
  }, [phase, privacy.skip_domains]);

  useEffect(() => {
    if (auth.status !== 'guest') return;
    const show = () => void getAnonId(deps.local).then((id) => setAnonShort(id.slice(0, 6)));
    show();
    return onAnonIdReplaced(deps.local, show); // cleared in another window: show the new id
  }, [auth.status, deps.local]);

  const blocked = phase.kind === 'done' ? bindBlocked(phase, privacy) : null;
  const bindUrl = phase.kind === 'done' && !blocked ? phase.bindUrl : null;

  async function bind(c: LookupCandidate) {
    // the settings may have changed since the lookup: check them again at the click (E11, E12)
    if (phase.kind !== 'done' || bindBlocked(phase, deps.settings.getState()) || !phase.bindUrl) return;
    await session.init(); // a reused result can be on screen before the session is restored (review 5)
    if (session.getState().status !== 'user') {
      prompt('bind_confirm'); // E14: nothing is sent
      return;
    }
    const id = c.claim.id;
    if (binds[id]?.kind === 'pending' || binds[id]?.kind === 'done') return;
    setBinds((b) => ({ ...b, [id]: { kind: 'pending' } }));
    // The user confirms the candidate the AI named: still the user's click, recorded as `ai` (13.1, chapter 12).
    const via = judge.kind === 'ok' && judge.sameId === id ? 'ai' : 'manual';
    const r = await api.POST('/api/v1/claims/{claim_id}/sources', {
      path: { claim_id: id },
      body: { url: phase.bindUrl, candidate_rank: c.rank, via },
    });
    if (r.error) {
      setBinds((b) => ({
        ...b,
        [id]: r.error.code === 'LOGIN_REQUIRED' ? { kind: 'idle' } : { kind: 'error', error: r.error },
      }));
      return;
    }
    setBinds((b) => ({ ...b, [id]: { kind: 'done' } }));
    // The reused result would still show this claim as a candidate.
    await forgetLookup(deps.cache, phase.tabId);
    telemetry.track({
      name: 'lookup_bind_confirmed',
      props: { claim_id: id, candidate_rank: c.rank, via },
    });
  }

  /**
   * 「AI 帮我判断」 (FR-PL-6): a guest gets the login prompt first and nothing is sent. The answer is dropped when a
   * new lookup started or another user signed in meanwhile (the hint would point at another list or another person).
   */
  async function askJudge(shown: LookupCandidate[]) {
    // `judge` is this render's value: until `pending` is drawn, the ref stops a second click (review 5).
    if (phase.kind !== 'done' || judge.kind === 'pending' || judgeStarting.current) return;
    judgeStarting.current = true;
    let user;
    let seq;
    try {
      await session.init();
      user = session.getState();
      if (user.status !== 'user') {
        prompt('ai_judge'); // CI-C-014
        return;
      }
      seq = ++judgeSeq.current;
      setJudge({ kind: 'pending' });
    } finally {
      judgeStarting.current = false;
    }
    const body = judgeRequest(shown, {
      title: phase.title,
      snippet: phase.snippet,
      urlHash: phase.data.url_hash,
    });
    const out = await runJudge(api, body);
    if (seq !== judgeSeq.current) return; // a new lookup has already reset the box
    const now = session.getState();
    if (out.kind === 'login' || now.status !== 'user' || now.user.id !== user.user.id) {
      setJudge({ kind: 'idle' });
      return;
    }
    setJudge(out);
    if (out.kind !== 'error')
      telemetry.track({
        name: 'ai_judge_requested',
        props: { candidate_count: body.candidate_ids.length, result: out.kind === 'ok' ? 'ok' : out.result },
      });
  }

  /** For the create form: a signed-in user goes on; a guest gets the login prompt (E14 / FR-AC-8). */
  async function ensureUser(): Promise<boolean> {
    await session.init();
    if (session.getState().status === 'user') return true;
    prompt('create_claim');
    return false;
  }

  /** The page address the create form may attach now (the settings are read again at the click). */
  function sourceAtClick(): string | null {
    if (phase.kind !== 'done' || bindBlocked(phase, deps.settings.getState())) return null;
    return phase.bindUrl;
  }

  async function clearRecords() {
    await clearLookupRecords({ cache: deps.cache, local: deps.local, telemetry, resetAnonId });
    if (session.getState().status === 'guest') setAnonShort((await getAnonId(deps.local)).slice(0, 6));
  }

  /** 「移出名单并查询」: removes every entry that covers this site (itself or a parent domain), then looks up. */
  async function unskip(host: string): Promise<void> {
    setUnskipError(null);
    const list = deps.settings.getState().skip_domains;
    const e = await deps.settings.update({ skip_domains: list.filter((d) => !isSkipped(host, [d])) });
    if (e) {
      setUnskipError(e);
      return;
    }
    await run();
  }

  const createForm = (heading: string) =>
    phase.kind === 'done' && phase.data.can_create ? (
      <CreateClaimForm
        key={phase.key}
        api={api}
        heading={heading}
        initialTitle={phase.title}
        sourceUrl={bindUrl}
        sourceNote={blocked ? SOURCE_WITHHELD[blocked] : null}
        sourceAtClick={sourceAtClick}
        ensureUser={ensureUser}
        userId={auth.status === 'user' ? auth.user.id : null}
        onCreated={() => {
          // The reused result is no longer true: the page may now be bound to the new claim.
          if (phase.kind === 'done') void forgetLookup(deps.cache, phase.tabId);
        }}
      />
    ) : null;

  return (
    <ConfigProvider theme={theme} locale={zhCN}>
      <div style={{ padding: 16, display: 'flex', flexDirection: 'column', gap: 16 }}>
        <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8 }}>
          <Typography.Text strong style={{ fontSize: 16 }}>
            有据
          </Typography.Text>
          <Space size={4}>
            {auth.status === 'user' ? (
              <>
                <Typography.Text>{auth.user.nickname}</Typography.Text>
                <Button size="small" type="link" onClick={() => void session.logout()}>
                  退出
                </Button>
              </>
            ) : auth.status === 'guest' ? (
              <>
                {anonShort && <Typography.Text type="secondary">访客 {anonShort}</Typography.Text>}
                <Button size="small" type="link" onClick={() => prompt('profile')}>
                  登录
                </Button>
              </>
            ) : null}
            <Button onClick={() => setSettingsOpen(true)}>设置</Button>
          </Space>
        </div>

        {(phase.kind === 'reading' || phase.kind === 'loading') && (
          <Spin tip="正在查询…">
            <div style={{ height: 48 }} />
          </Spin>
        )}
        {phase.kind === 'unsupported' && <Alert type="info" showIcon message={MSG_UNSUPPORTED} />}
        {phase.kind === 'skipped' && (
          <Skipped
            key={phase.host ?? ''}
            host={phase.host}
            list={privacy.skip_domains}
            error={unskipError}
            onUnskip={unskip}
            onOpenSettings={() => setSettingsOpen(true)}
          />
        )}
        {phase.kind === 'readError' && (
          <Alert
            type="warning"
            showIcon
            message="无法读取当前页面，请点击浏览器工具栏中的「有据」图标后重试"
          />
        )}
        {phase.kind === 'error' && <Alert type="warning" showIcon message={MSG_UNAVAILABLE} />}
        {phase.kind === 'done' && (
          <Result
            phase={phase}
            deps={deps}
            auth={auth}
            binds={binds}
            judge={judge}
            onJudge={(shown) => void askJudge(shown)}
            bindBlocked={blocked ? BIND_BLOCKED[blocked] : null}
            onBind={(c) => void bind(c)}
            onCardLogin={prompt}
            createForm={createForm}
          />
        )}

        {phase.kind !== 'reading' && phase.kind !== 'loading' && phase.kind !== 'unsupported' && (
          <div>
            <Button size="small" onClick={() => void run()}>
              重新查询
            </Button>
          </div>
        )}
      </div>
      <LoginDialog
        open={login.open}
        prompted={login.prompted}
        session={session}
        onClose={() => setLogin({ open: false, prompted: false })}
      />
      <SettingsDrawer
        open={settingsOpen}
        onClose={() => setSettingsOpen(false)}
        settings={deps.settings}
        signedIn={auth.status === 'user'}
        currentHost={phase.kind === 'done' ? phase.host : phase.kind === 'skipped' ? phase.host : null}
        onClear={clearRecords}
      />
    </ConfigProvider>
  );
}

const TITLE = { fontSize: 18, fontWeight: 700 } as const;
const COLUMN = { display: 'flex', flexDirection: 'column' } as const;

/**
 * E11 (prototype 未查询): the site is on the skip list, so the page was not read and nothing was asked. Names the
 * entry that covers the site and offers 「移出名单并查询」 and 「打开隐私设置」.
 */
function Skipped({
  host,
  list,
  error,
  onUnskip,
  onOpenSettings,
}: {
  host: string | null;
  list: readonly string[];
  error: UiError | null;
  onUnskip: (host: string) => Promise<void>;
  onOpenSettings: () => void;
}) {
  const [busy, setBusy] = useState(false);
  // Every entry that covers this site: 「移出名单并查询」 removes all of them, so all are named.
  const entries = host === null ? [] : list.filter((d) => isSkipped(host, [d]));
  return (
    <div data-testid="skipped" style={{ ...COLUMN, gap: 12 }}>
      <Typography.Text style={TITLE}>{MSG_SKIPPED}</Typography.Text>
      <Typography.Text>
        {entries.length > 0 ? `你把 ${entries.join('、')} 加入了不查询名单，` : ''}
        所以没有读取这个页面，也没有查询。
      </Typography.Text>
      {host !== null && entries.length > 0 && (
        <Button
          type="primary"
          size="large"
          loading={busy}
          onClick={() => {
            setBusy(true);
            void onUnskip(host).finally(() => setBusy(false));
          }}
        >
          移出名单并查询
        </Button>
      )}
      <Button size="large" onClick={onOpenSettings}>
        打开隐私设置
      </Button>
      {error && <Alert type="error" showIcon message={errorText(error)} />}
    </div>
  );
}

function Result({
  phase,
  deps,
  auth,
  binds,
  judge,
  onJudge,
  bindBlocked,
  onBind,
  onCardLogin,
  createForm,
}: {
  phase: Extract<Phase, { kind: 'done' }>;
  deps: PanelDeps;
  auth: SessionState;
  binds: Record<string, BindState>;
  judge: JudgeState;
  onJudge: (shown: LookupCandidate[]) => void;
  bindBlocked: string | null;
  onBind: (c: LookupCandidate) => void;
  onCardLogin: (trigger: CardLoginTrigger) => void;
  createForm: (heading: string) => React.ReactNode;
}) {
  const { data } = phase;
  const invite = data.can_create ? '如果页面里的说法可以查证，可以由你发起核实。' : null;
  switch (data.result_type) {
    case 'unverifiable': // E56: no entry to start a verification
      return (
        <div data-testid="unverifiable" style={{ ...COLUMN, gap: 4 }}>
          <Typography.Text style={TITLE}>这个页面暂不核实</Typography.Text>
          <Typography.Text>该页面属于暂不核实的内容（如商品广告）。</Typography.Text>
        </div>
      );
    case 'none':
      if (data.similar_unavailable) {
        // CI-B-036 (1): the exact match is complete (none bound), but the related claims could not be computed now.
        // Not 「暂无说法」: that would send the user to start a claim that may already exist. 「重新查询」 below asks
        // again (the answer is not reused); `can_create` is unchanged, so the entry stays, without the invite line.
        return (
          <>
            <div style={{ ...COLUMN, gap: 8 }}>
              <Typography.Text style={TITLE}>这个网页还没有关联说法</Typography.Text>
              <Alert
                data-testid="similar-unavailable"
                type="warning"
                showIcon
                message={MSG_SIMILAR_UNAVAILABLE}
              />
            </div>
            {createForm('发起核实')}
          </>
        );
      }
      return (
        <>
          <div style={{ ...COLUMN, gap: 4 }}>
            <Typography.Text style={TITLE}>暂无说法</Typography.Text>
            <Typography.Text type="secondary">这个网页还没有关联说法。{invite}</Typography.Text>
          </div>
          {createForm('发起核实')}
        </>
      );
    case 'exact':
      return (
        <div style={{ ...COLUMN, gap: 8 }}>
          <Typography.Text type="secondary">已匹配说法</Typography.Text>
          <MatchedList
            api={deps.api}
            claims={data.exact.slice(0, EXACT_SHOWN)}
            auth={auth}
            onLoginPrompt={onCardLogin}
          />
        </div>
      );
    case 'related': {
      const shown = [...data.candidates].sort((a, b) => a.rank - b.rank).slice(0, 5);
      return (
        <>
          <div style={{ ...COLUMN, gap: 4 }}>
            <Typography.Text style={TITLE}>这个网页还没有关联说法</Typography.Text>
            {invite && <Typography.Text type="secondary">{invite}</Typography.Text>}
          </div>
          <div style={{ ...COLUMN, gap: 8 }}>
            <Typography.Text strong>可能相关的说法</Typography.Text>
            <Typography.Text type="secondary">仅为推荐，点「就是这条」后才关联到当前网址</Typography.Text>
            <JudgeBox state={judge} shown={shown.map((c) => c.claim.id)} onJudge={() => onJudge(shown)} />
            <CandidateList
              candidates={shown}
              binds={binds}
              onBind={onBind}
              bindDisabledReason={bindBlocked}
            />
          </div>
          {createForm('都不是？发起核实')}
        </>
      );
    }
  }
}

type Blocked = keyof typeof BIND_BLOCKED;

/** Why the page URL cannot be bound or attached now, or null (E24 too long, E12 full-URL lookup off, E11 skipped). */
function bindBlocked(phase: Extract<Phase, { kind: 'done' }>, privacy: PrivacySettings): Blocked | null {
  if (phase.withheld !== null || !phase.bindUrl) return phase.withheld ?? 'too_long';
  if (!privacy.full_url_lookup) return 'setting';
  if (isSkipped(phase.host, privacy.skip_domains)) return 'skipped';
  return null;
}
