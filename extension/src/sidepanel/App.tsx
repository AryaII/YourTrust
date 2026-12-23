import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from 'react';
import { Alert, Button, ConfigProvider, Empty, Space, Spin, Typography } from 'antd';
import zhCN from 'antd/locale/zh_CN';
import type { LookupCandidate, LookupResponse } from '../api/types';
import { getAnonId, type LoginTrigger } from '../lib/telemetry';
import {
  MSG_UNAVAILABLE,
  MSG_UNSUPPORTED,
  cachedLookup,
  forgetLookup,
  prepareLookup,
  runLookup,
  storeLookup,
} from '../lookup/lookup';
import { theme } from '../shared/theme';
import { webUrl } from '../shared/config';
import { ClaimList, type BindState } from './ClaimList';
import { UnsupportedPageError, type PanelDeps } from './deps';
import { LoginDialog } from './LoginDialog';

/** 13.1: exact hits show at most 3 claims, the first one open. */
export const EXACT_SHOWN = 3;

type Phase =
  | { kind: 'reading' }
  | { kind: 'unsupported' } // E23
  | { kind: 'readError' }
  | { kind: 'loading' }
  | { kind: 'error' } // E13
  | {
      kind: 'done';
      data: LookupResponse;
      bindUrl: string | null;
      title: string;
      tabId?: number;
      key: string;
    };

export default function App({ deps }: { deps: PanelDeps }) {
  const { session, api, telemetry } = deps;
  const auth = useSyncExternalStore(session.subscribe, session.getState);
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
    setPhase({ kind: 'reading' });
    setBinds({});
    let tab;
    try {
      tab = await deps.read();
    } catch (e) {
      setPhase({ kind: e instanceof UnsupportedPageError ? 'unsupported' : 'readError' });
      return;
    }
    const prep = await prepareLookup(tab.page);
    if (!prep.ok) {
      setPhase({ kind: 'unsupported' }); // E23: no request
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
    const r = await runLookup(api, prep.request);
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

  useEffect(() => {
    if (auth.status !== 'guest') return;
    void getAnonId(deps.local).then((id) => setAnonShort(id.slice(0, 6)));
  }, [auth.status, deps.local]);

  async function bind(c: LookupCandidate) {
    if (phase.kind !== 'done' || !phase.bindUrl) return;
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
    window.open(webUrl.createClaim(phase.title, phase.bindUrl), '_blank', 'noopener');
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

        <div style={{ marginTop: 12 }}>
          {(phase.kind === 'reading' || phase.kind === 'loading') && (
            <Spin tip="正在查询…">
              <div style={{ height: 48 }} />
            </Spin>
          )}
          {phase.kind === 'unsupported' && <Alert type="info" showIcon message={MSG_UNSUPPORTED} />}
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
              onBind={(c) => void bind(c)}
              startEntry={startEntry}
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
    </ConfigProvider>
  );
}

function Result({
  phase,
  deps,
  binds,
  onBind,
  startEntry,
}: {
  phase: Extract<Phase, { kind: 'done' }>;
  deps: PanelDeps;
  binds: Record<string, BindState>;
  onBind: (c: LookupCandidate) => void;
  startEntry: React.ReactNode;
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
            bindDisabledReason={phase.bindUrl ? null : '网址过长，无法关联'}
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
