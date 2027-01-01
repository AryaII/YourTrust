import { Alert, Card, Result, Space, Spin, Steps, Tag, Typography, theme as antTheme } from 'antd';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { api } from '../api/client';
import { asUiError, unwrap } from '../api/query';
import type { components } from '../api/schema';
import { ExternalLink, MaterialLinks } from '../components/ExternalLink';
import { FavouriteButton } from '../components/FavouriteButton';
import { QueryError, RefetchError } from '../components/QueryError';
import { AiProcessPanel } from '../components/bounty/AiProcessPanel';
import { BountyActions } from '../components/bounty/BountyActions';
import { RatingCard } from '../components/bounty/RatingCard';
import {
  isTerminal,
  pointState,
  progressPath,
  roleBanner,
  stateText,
  takeCondition,
  waitText,
} from '../components/bounty/bountyProgress';
import { useSession } from '../auth/useSession';
import { bountyKey } from '../components/bounty/useBountyAction';
import { BOUNTY_STATUS_LABEL, MODE_LABEL } from '../lib/bountyLabels';
import {
  HOLD_STATE_LABEL,
  PRECHECK_LABEL,
  lastFailedSubmission,
  submissionsLeft,
  timelineReason,
} from '../lib/bountyRules';
import { DOMAIN_LABEL } from '../lib/claimLabels';
import { formatTime } from '../lib/time';

type BountyDetail = components['schemas']['BountyDetail'];
type Submission = components['schemas']['Submission'];

const ROLE_NOTE: Record<BountyDetail['my_role'], string> = {
  poster: '你是发起人',
  taker: '你是接单人',
  other: '',
};

const PRECHECK_COLOR: Record<Submission['precheck_status'], string> = {
  pending: 'processing',
  pass: 'success',
  fail: 'error',
  skipped: 'warning',
};

/**
 * One submission with its evidence items. `publicResult` (FR-BT-9): the accepted submission as a reader who is not a
 * party sees it once the result is public: the evidence, the note, the materials and the AI summary as a party sees
 * them, without the pre-check tag and reasons (pre-check stays with the parties; the server sends no reasons).
 */
function SubmissionItem({ s, publicResult = false }: { s: Submission; publicResult?: boolean }) {
  return (
    <Card
      size="small"
      data-testid="submission"
      title={publicResult ? '被验收的提交' : `第 ${s.seq} 次提交`}
      extra={
        publicResult ? undefined : (
          <Tag color={PRECHECK_COLOR[s.precheck_status]}>{PRECHECK_LABEL[s.precheck_status]}</Tag>
        )
      }
    >
      <Space direction="vertical" style={{ width: '100%' }}>
        <Typography.Text type="secondary">{formatTime(s.created_at)}</Typography.Text>
        {!publicResult && s.precheck_reasons.length > 0 && (
          <div data-testid="precheck-reasons">
            <Typography.Text strong>初审意见：</Typography.Text>
            <ul style={{ margin: 0 }}>
              {s.precheck_reasons.map((r, i) => (
                <li key={i}>
                  <Typography.Text style={{ whiteSpace: 'pre-wrap' }}>{r}</Typography.Text>
                </li>
              ))}
            </ul>
          </div>
        )}
        {s.evidence.map((e, i) => (
          <Card key={i} size="small" type="inner" data-testid="submission-evidence">
            <Space direction="vertical" size={4} style={{ width: '100%' }}>
              <Tag color={e.stance === 'support' ? 'green' : 'red'}>
                {e.stance === 'support' ? '支持' : '反驳'}
              </Tag>
              <Typography.Paragraph style={{ whiteSpace: 'pre-wrap', marginBottom: 0 }}>
                {e.body}
              </Typography.Paragraph>
              {e.source_url && (
                <Typography.Text>
                  来源：
                  <ExternalLink url={e.source_url} />
                </Typography.Text>
              )}
              {e.materials ? (
                <MaterialLinks materials={e.materials} />
              ) : (
                // A server without CI-C-005 (1) sends only the keys: show how many files there are.
                e.material_keys &&
                e.material_keys.length > 0 && (
                  <Typography.Text type="secondary" data-testid="material-count">
                    材料 {e.material_keys.length} 个
                  </Typography.Text>
                )
              )}
            </Space>
          </Card>
        ))}
        {s.note && (
          <Typography.Paragraph style={{ whiteSpace: 'pre-wrap', marginBottom: 0 }}>
            补充说明：{s.note}
          </Typography.Paragraph>
        )}
        {s.ai_process && <AiProcessPanel p={s.ai_process} />}
      </Space>
    </Card>
  );
}

/** The prototype's 悬赏进度 bar: the steps already passed, the current one, the ones still ahead. */
function ProgressSteps({ d }: { d: BountyDetail }) {
  const status = d.bounty.status;
  const path = progressPath(status, d.timeline);
  return (
    <div role="group" aria-label="悬赏进度" data-testid="bounty-steps">
      <Steps
        size="small"
        current={path.indexOf(status)}
        status={isTerminal(status) ? 'finish' : 'process'}
        items={path.map((s) => ({ title: s === 'end' ? '结束' : BOUNTY_STATUS_LABEL[s] }))}
      />
    </div>
  );
}

/**
 * Route `/bounties/:bountyId` (login only; FR-BT-3, FR-BT-4, FR-BT-6, FR-BT-7), laid out as the owner's prototype
 * `docs/prototype/Detail.dc.html` (poster) and `DetailTaker.dc.html` (taker): the role banner, a header (the claim
 * title, 「悬赏 N 积分（已冻结）· 关联说法」, the acceptance criteria, the viewer's role and the card facts), the
 * progress bar, one panel for the current state (its name, a sentence for the viewer's side, the submitted
 * evidence, the reasons, the viewer's own actions from `allowed_actions`, or whose turn it is), then 操作记录 from
 * the timeline. Anyone else gets only what the server sends (spec 13.4: card information outside 待接单). All user
 * and AI text is plain text. What the prototype shows and the contract lacks is not built (CI-D-007).
 */
export default function BountyDetailPage() {
  const { bountyId = '' } = useParams();
  const { token } = antTheme.useToken();
  const session = useSession();
  const qc = useQueryClient();
  const q = useQuery({
    queryKey: bountyKey(bountyId),
    queryFn: () =>
      unwrap(api.GET('/api/v1/bounties/{bounty_id}', { params: { path: { bounty_id: bountyId } } })),
  });

  if (q.isPending) return <Spin />;
  if (q.isError && asUiError(q.error).status === 404)
    return <Result status="404" title="悬赏不存在" extra={<Link to="/bounties">回到悬赏大厅</Link>} />;
  // CI-C-020: the whole-page box only when there is nothing to show; otherwise the bar above the title.
  if (q.isLoadingError) return <QueryError error={q.error} onRetry={() => void q.refetch()} />;

  const d = q.data;
  const b = d.bounty;
  const party = d.my_role !== 'other';
  const banner = roleBanner(d.my_role);
  const text = stateText(d);
  const wait = waitText(d);
  const condition = takeCondition(
    d,
    session.status === 'user',
    session.user?.reputation,
    `${DOMAIN_LABEL[b.claim.domain] ?? b.claim.domain}领域`,
  );
  const failed =
    d.my_role === 'taker' && b.status === 'in_progress' ? lastFailedSubmission(d.submissions) : null;
  // 「还可提交 n 次」 only when the server says a submit would succeed now (CI-A-012 (2)): after the deadline or at
  // the limit it is not offered, and the page does not guess from the deadline or the count itself.
  const canSubmit = d.allowed_actions.includes('submit');
  const box = {
    background: token.colorBgContainer,
    borderRadius: token.borderRadiusLG,
    padding: `${token.paddingSM}px ${token.padding}px`,
  };

  return (
    <Space direction="vertical" size="large" style={{ width: '100%' }}>
      <RefetchError query={q} />
      {banner && <Alert type="info" message={banner} data-testid="role-banner" />}

      <div
        data-testid="bounty-detail"
        style={{ display: 'flex', flexDirection: 'column', gap: token.marginXS }}
      >
        {/* The prototype (`Detail.dc.html`) puts 收藏 right of the title (FR-CL-7). */}
        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            gap: token.margin,
            flexWrap: 'wrap',
          }}
        >
          <Typography.Title level={1} style={{ margin: 0, fontSize: token.fontSizeHeading2 }}>
            {b.claim.title}
          </Typography.Title>
          {/* FR-CL-7: `my_favourite_id` absent (older server) = unknown, null = not saved (CI-C-017 (1)) */}
          <FavouriteButton
            key={b.id}
            target="bounty"
            targetId={b.id}
            savedId={d.my_favourite_id}
            onChanged={() => void qc.invalidateQueries({ queryKey: bountyKey(b.id) })}
          />
        </div>
        <Typography.Text type="secondary">
          悬赏{' '}
          <Typography.Text strong data-testid="bounty-reward">
            {b.reward} 积分
          </Typography.Text>
          （{pointState(b.status)}）· 关联说法：<Link to={`/claims/${b.claim.id}`}>{b.claim.title}</Link>
        </Typography.Text>
        <div>
          验收标准：
          <span style={{ whiteSpace: 'pre-wrap' }} data-testid="acceptance-criteria">
            {d.acceptance_criteria}
          </span>
        </div>
        {ROLE_NOTE[d.my_role] && (
          <Typography.Text type="secondary" data-testid="role-note">
            {ROLE_NOTE[d.my_role]}
          </Typography.Text>
        )}
        {condition && (
          <Typography.Text type="secondary" data-testid="take-condition">
            {condition}
          </Typography.Text>
        )}
        <Space wrap split="·" size={token.marginXS} data-testid="bounty-facts">
          <Typography.Text type="secondary">{DOMAIN_LABEL[b.claim.domain] ?? b.claim.domain}</Typography.Text>
          <Typography.Text type="secondary">{MODE_LABEL[b.mode]}</Typography.Text>
          <Typography.Text type="secondary">发起人 {b.poster.nickname}</Typography.Text>
          <Typography.Text type="secondary">接单人 {d.taker?.nickname ?? '暂无'}</Typography.Text>
          <Typography.Text type="secondary">截止 {formatTime(b.deadline)}</Typography.Text>
          <Typography.Text type="secondary">信誉门槛 {b.min_reputation} 分</Typography.Text>
          <Typography.Text type="secondary">发布于 {formatTime(b.created_at)}</Typography.Text>
          {party && b.mode === 'human' && (
            <Typography.Text type="secondary">
              补偿金{' '}
              <span data-testid="compensation-hold">
                {d.compensation_hold} 积分（{HOLD_STATE_LABEL[d.hold_state]}）
              </span>
            </Typography.Text>
          )}
          {d.ai_precheck_skipped && <Tag color="warning">AI 初审未完成</Tag>}
        </Space>
      </div>

      <ProgressSteps d={d} />

      <section
        data-testid="bounty-state"
        style={{
          background: token.colorFillAlter,
          borderRadius: token.borderRadiusLG,
          padding: token.paddingLG,
          display: 'flex',
          flexDirection: 'column',
          gap: token.marginSM,
        }}
      >
        <Typography.Title level={4} style={{ margin: 0 }} data-testid="bounty-status">
          {BOUNTY_STATUS_LABEL[b.status]}
        </Typography.Title>
        {text && <div data-testid="state-text">{text}</div>}

        {failed && (
          <Alert
            type="warning"
            showIcon
            data-testid="precheck-failed"
            message={`第 ${failed.seq} 次提交被 AI 初审退回${canSubmit ? `，还可提交 ${submissionsLeft(d)} 次` : ''}`}
            description={
              failed.precheck_reasons.length ? (
                <ul style={{ margin: 0 }}>
                  {failed.precheck_reasons.map((r, i) => (
                    <li key={i} style={{ whiteSpace: 'pre-wrap' }}>
                      {r}
                    </li>
                  ))}
                </ul>
              ) : undefined
            }
          />
        )}

        {party && d.submissions.length > 0 && (
          <div
            data-testid="submissions"
            style={{ display: 'flex', flexDirection: 'column', gap: token.marginXS }}
          >
            <Typography.Text strong>提交的证据（{d.submissions.length} 次）</Typography.Text>
            {[...d.submissions]
              .sort((x, y) => y.seq - x.seq)
              .map((s) => (
                <SubmissionItem key={s.id} s={s} />
              ))}
          </div>
        )}

        {party && d.submissions.length === 0 && (
          <Typography.Text type="secondary" data-testid="no-submissions">
            还没有提交
          </Typography.Text>
        )}

        {d.reject_reason && (
          <div style={box} data-testid="reject-reason">
            发起人不通过的原因：<span style={{ whiteSpace: 'pre-wrap' }}>{d.reject_reason}</span>
          </div>
        )}

        <BountyActions detail={d} />

        {wait && (
          <Typography.Text type="secondary" data-testid="wait-text">
            {wait}
          </Typography.Text>
        )}
        {d.arbitration_id && (
          <Link to={`/arbitrations/${d.arbitration_id}`} data-testid="arbitration-link">
            {b.status === 'arbitrating' ? '去仲裁页陈述或查看调解方案' : '查看仲裁'}
          </Link>
        )}
        {/* FR-BT-9 (CI-A-031): a non-party gets the accepted submission only from result_public_at on; before
            that the array is empty and the page shows the card alone, with no preview of the result. */}
        {!party && d.submissions.length > 0 && (
          <div
            data-testid="public-result"
            style={{ display: 'flex', flexDirection: 'column', gap: token.marginXS }}
          >
            <Typography.Text strong>公开的核实结果</Typography.Text>
            {d.submissions.map((s) => (
              <SubmissionItem key={s.id} s={s} publicResult />
            ))}
          </div>
        )}

        {!party && b.status !== 'open' && d.submissions.length === 0 && (
          <Typography.Text type="secondary" data-testid="card-only">
            提交记录和验收结果只有发起人和接单人能看到。
          </Typography.Text>
        )}
      </section>

      {/* FR-BT-8: the parties of a completed bounty; nothing for anybody else (CI-O-008). */}
      {/* keyed: moving to another bounty starts a fresh form (no stars or 已评价 carried over) */}
      <RatingCard key={b.id} d={d} />

      {d.timeline.length > 0 && (
        <section data-testid="bounty-timeline">
          <Typography.Text strong>操作记录</Typography.Text>
          {d.timeline.map((t, i) => (
            <div key={i} data-testid="timeline-item">
              {timelineReason(t)}，进入「{BOUNTY_STATUS_LABEL[t.to_status]}」{' '}
              <Typography.Text type="secondary">{formatTime(t.created_at)}</Typography.Text>
            </div>
          ))}
        </section>
      )}
    </Space>
  );
}
