import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from 'react';
import { Alert, Button, ConfigProvider, Empty, Space, Spin, Typography } from 'antd';
import zhCN from 'antd/locale/zh_CN';
import type { LookupCandidate, LookupResponse } from '../api/types';
import { getAnonId, onAnonIdReplaced, resetAnonId, type LoginTrigger } from '../lib/telemetry';
import {
  LOOKUP_TIMEOUT_MS,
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
import { isSkipped, type PrivacySettings } from '../settings/privacy';
import { theme } from '../shared/theme';
import { webUrl } from '../shared/config';
import { ClaimList, type BindState } from './ClaimList';
import { SkippedPageError, UnsupportedPageError, type PanelDeps } from './deps';
import { LoginDialog } from './LoginDialog';
import { SettingsDrawer } from './SettingsDrawer';

/** 13.1: exact hits show at most 3 claims, the first one open. */
export const EXACT_SHOWN = 3;

export const MSG_SKIPPED = '当前网站在不查询名单中，未读取页面，也未发起查询'; // E11
const BIND_BLOCKED = {
  too_long: '网址过长，无法关联', // E24
  setting: '已关闭完整网址查询，无法关联', // E12
  skipped: '当前网站在不查询名单中，无法关联', // E11
} as const;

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
  const [login, setLogin] = useState<{ open: boolean; prompted: boolean }>({ open: false, prompted: false });
  const [anonShort, setAnonShort] = useState('');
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
    // FR-PL-4: the settings decide what is read and sent. A signed-in user's account settings are read first (at most
    // SETTINGS_WAIT_MS, then the local copy); that wait counts against the 3-second limit (E13).
    const privacy = await deps.settings.resolve();
    if (!privacy) {
      setPhase({ kind: 'error' }); // E13: the settings could not be read, so nothing is read or sent
      return;
    }
    let tab;
    try {
      tab = await deps.read((url) => {
        const ph = pageHost(url);
        return ph !== null && isSkipped(ph.host, privacy.skip_domains);
      });
    } catch (e) {
      if (e instanceof SkippedPageError) {
        setPhase({ kind: 'skipped', host: null }); // E11: not read, no request, no lookup event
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

  // E11: once the current site is on the skip list, its result leaves the screen and nothing more is offered for it
  // (review 7a).
  useEffect(() => {
    if (phase.kind === 'done' && isSkipped(phase.host, privacy.skip_domains))
      setPhase({ kind: 'skipped', host: phase.host });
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
    const r = await api.POST('/api/v1/claims/{claim_id}/sources', {
      path: { claim_id: id },
      body: { url: phase.bindUrl, candidate_rank: c.rank, via: 'manual' },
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
      props: { claim_id: id, candidate_rank: c.rank, via: 'manual' },
    });
  }

  async function startClaim() {
    if (phase.kind !== 'done') return;
    // Wait only while the session is still being restored: an await before window.open can lose the click's user
    // gesture and the new tab would be blocked.
    if (session.getState().status === 'loading') await session.init();
    if (session.getState().status !== 'user') {
      prompt('create_claim');
      return;
    }
    // E12: with full-URL lookup off the website form gets the title only, not the address
    window.open(webUrl.createClaim(phase.title, bindUrl), '_blank', 'noopener');
  }

  async function clearRecords() {
    await clearLookupRecords({ cache: deps.cache, local: deps.local, telemetry, resetAnonId });
    if (session.getState().status === 'guest') setAnonShort((await getAnonId(deps.local)).slice(0, 6));
  }

  const startEntry =
    phase.kind === 'done' && phase.data.can_create ? (
      <Button onClick={() => void startClaim()}>发起核实</Button>
    ) : null;

  return (
    <ConfigProvider theme={theme} locale={zhCN}>
      <div style={{ padding: 16 }}>
        <Space style={{ width: '100%', justifyContent: 'space-between' }} align="center">
          <Typography.Title level={4} style={{ margin: 0 }}>
            有据 YourTrust
          </Typography.Title>
          <Space size={4}>
            <Button size="small" type="link" onClick={() => setSettingsOpen(true)}>
              设置
            </Button>
            {auth.status === 'user' ? (
              <Space size={4}>
                <Typography.Text>{auth.user.nickname}</Typography.Text>
                <Button size="small" type="link" onClick={() => void session.logout()}>
                  退出
                </Button>
              </Space>
            ) : auth.status === 'guest' ? (
              <Space size={4}>
                {anonShort && <Typography.Text type="secondary">访客 {anonShort}</Typography.Text>}
                <Button size="small" type="link" onClick={() => prompt('profile')}>
                  登录
                </Button>
              </Space>
            ) : null}
          </Space>
        </Space>

        <div style={{ marginTop: 12 }}>
          {(phase.kind === 'reading' || phase.kind === 'loading') && (
            <Spin tip="正在查询…">
              <div style={{ height: 48 }} />
            </Spin>
          )}
          {phase.kind === 'unsupported' && <Alert type="info" showIcon message={MSG_UNSUPPORTED} />}
          {phase.kind === 'skipped' && (
            <Alert
              type="info"
              showIcon
              message={MSG_SKIPPED}
              action={
                <Button size="small" onClick={() => setSettingsOpen(true)}>
                  打开设置
                </Button>
              }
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
              binds={binds}
              bindBlocked={blocked}
              onBind={(c) => void bind(c)}
              startEntry={startEntry}
              voting={{ auth, onLoginPrompt: () => prompt('vote') }}
            />
          )}
        </div>

        {phase.kind !== 'reading' && phase.kind !== 'loading' && phase.kind !== 'unsupported' && (
          <Button style={{ marginTop: 12 }} size="small" onClick={() => void run()}>
            重新查询
          </Button>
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

function Result({
  phase,
  deps,
  binds,
  bindBlocked,
  onBind,
  startEntry,
  voting,
}: {
  phase: Extract<Phase, { kind: 'done' }>;
  deps: PanelDeps;
  binds: Record<string, BindState>;
  bindBlocked: string | null;
  onBind: (c: LookupCandidate) => void;
  startEntry: React.ReactNode;
  /** Offered on the claims bound to this page (prototype: 已匹配), not on the candidates. */
  voting: React.ComponentProps<typeof ClaimList>['voting'];
}) {
  const { data } = phase;
  switch (data.result_type) {
    case 'unverifiable': // E56: no entry to start a verification
      return (
        <Alert
          type="info"
          showIcon
          message="暂不核实"
          description="该页面属于暂不核实的内容（如商品广告）。"
        />
      );
    case 'none':
      return <Empty description="暂无说法">{startEntry}</Empty>;
    case 'exact':
      return (
        <Space direction="vertical" style={{ width: '100%' }}>
          <Typography.Text type="secondary">当前网址已关联的说法</Typography.Text>
          <ClaimList
            api={deps.api}
            rows={data.exact.slice(0, EXACT_SHOWN).map((claim) => ({ claim }))}
            openFirst
            voting={voting}
          />
        </Space>
      );
    case 'related':
      return (
        <Space direction="vertical" style={{ width: '100%' }}>
          <Typography.Text type="secondary">
            可能相关的说法（仅为推荐，点「就是这条」后才关联到当前网址）
          </Typography.Text>
          <ClaimList
            api={deps.api}
            rows={[...data.candidates]
              .sort((a, b) => a.rank - b.rank)
              .slice(0, 5)
              .map((c) => ({ claim: c.claim, candidate: c }))}
            openFirst={false}
            binds={binds}
            onBind={onBind}
            bindDisabledReason={bindBlocked}
          />
          {startEntry && (
            <Space>
              <Typography.Text type="secondary">都不是？</Typography.Text>
              {startEntry}
            </Space>
          )}
        </Space>
      );
  }
}

/** Why 「就是这条」 cannot bind the page URL now, or null (E24 too long, E12 full-URL lookup off, E11 skipped). */
function bindBlocked(phase: Extract<Phase, { kind: 'done' }>, privacy: PrivacySettings): string | null {
  if (phase.withheld !== null || !phase.bindUrl) return BIND_BLOCKED[phase.withheld ?? 'too_long'];
  if (!privacy.full_url_lookup) return BIND_BLOCKED.setting;
  if (isSkipped(phase.host, privacy.skip_domains)) return BIND_BLOCKED.skipped;
  return null;
}
