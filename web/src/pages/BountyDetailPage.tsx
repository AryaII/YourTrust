import { Alert, Card, Descriptions, Empty, Result, Space, Spin, Tag, Timeline, Typography } from 'antd';
import { useQuery } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { api } from '../api/client';
import { asUiError, unwrap } from '../api/query';
import type { components } from '../api/schema';
import { ExternalLink, MaterialLinks } from '../components/ExternalLink';
import { QueryError } from '../components/QueryError';
import { BountyActions } from '../components/bounty/BountyActions';
import { bountyKey } from '../components/bounty/useBountyAction';
import { BOUNTY_STATUS_COLOR, BOUNTY_STATUS_LABEL, MODE_LABEL } from '../lib/bountyLabels';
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

const ROLE_LABEL: Record<BountyDetail['my_role'], string> = {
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

function SubmissionItem({ s }: { s: Submission }) {
  return (
    <Card
      size="small"
      data-testid="submission"
      title={`第 ${s.seq} 次提交`}
      extra={<Tag color={PRECHECK_COLOR[s.precheck_status]}>{PRECHECK_LABEL[s.precheck_status]}</Tag>}
    >
      <Space direction="vertical" style={{ width: '100%' }}>
        <Typography.Text type="secondary">{formatTime(s.created_at)}</Typography.Text>
        {s.precheck_reasons.length > 0 && (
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
      </Space>
    </Card>
  );
}

/**
 * Route `/bounties/:bountyId` (login only; FR-BT-3, FR-BT-4, FR-BT-6, FR-BT-7). The card, the acceptance criteria
 * and the viewer's own actions (`BountyActions`, from `allowed_actions`). The poster and the taker also see the
 * submissions with the AI precheck result, the reject reason and the timeline; anyone else gets only what the
 * server sends (spec 13.4: card information outside 待接单). All user and AI text is plain text.
 */
export default function BountyDetailPage() {
  const { bountyId = '' } = useParams();
  const q = useQuery({
    queryKey: bountyKey(bountyId),
    queryFn: () =>
      unwrap(api.GET('/api/v1/bounties/{bounty_id}', { params: { path: { bounty_id: bountyId } } })),
  });

  if (q.isPending) return <Spin />;
  if (q.isError) {
    if (asUiError(q.error).status === 404)
      return <Result status="404" title="悬赏不存在" extra={<Link to="/bounties">回到悬赏大厅</Link>} />;
    return <QueryError error={q.error} onRetry={() => void q.refetch()} />;
  }

  const d = q.data;
  const b = d.bounty;
  const party = d.my_role !== 'other';
  const failed =
    d.my_role === 'taker' && b.status === 'in_progress' ? lastFailedSubmission(d.submissions) : null;
  // 「还可提交 n 次」 only when the server says a submit would succeed now (CI-A-012 (2)): after the deadline or at
  // the limit it is not offered, and the page does not guess from the deadline or the count itself.
  const canSubmit = d.allowed_actions.includes('submit');

  return (
    <Space direction="vertical" size="large" style={{ width: '100%' }}>
      <Card
        data-testid="bounty-detail"
        title={
          <Space wrap>
            <Link to={`/claims/${b.claim.id}`}>{b.claim.title}</Link>
          </Space>
        }
        extra={
          <Typography.Text strong style={{ fontSize: 18 }} data-testid="bounty-reward">
            {b.reward} 积分
          </Typography.Text>
        }
      >
        <Space wrap style={{ marginBottom: 12 }}>
          <Tag color={BOUNTY_STATUS_COLOR[b.status]} data-testid="bounty-status">
            {BOUNTY_STATUS_LABEL[b.status]}
          </Tag>
          <Tag>{MODE_LABEL[b.mode]}</Tag>
          <Tag>{DOMAIN_LABEL[b.claim.domain] ?? b.claim.domain}</Tag>
          {d.ai_precheck_skipped && <Tag color="warning">AI 初审未完成</Tag>}
          {ROLE_LABEL[d.my_role] && <Tag color="blue">{ROLE_LABEL[d.my_role]}</Tag>}
        </Space>
        <Descriptions size="small" column={{ xs: 1, sm: 2 }}>
          <Descriptions.Item label="发起人">{b.poster.nickname}</Descriptions.Item>
          <Descriptions.Item label="接单人">{d.taker?.nickname ?? '暂无'}</Descriptions.Item>
          <Descriptions.Item label="截止时间">{formatTime(b.deadline)}</Descriptions.Item>
          <Descriptions.Item label="信誉门槛">{b.min_reputation} 分</Descriptions.Item>
          <Descriptions.Item label="发布时间">{formatTime(b.created_at)}</Descriptions.Item>
          {party && b.mode === 'human' && (
            <Descriptions.Item label="补偿金">
              <span data-testid="compensation-hold">
                {d.compensation_hold} 积分（{HOLD_STATE_LABEL[d.hold_state]}）
              </span>
            </Descriptions.Item>
          )}
        </Descriptions>
        <Typography.Title level={5}>验收标准</Typography.Title>
        <Typography.Paragraph style={{ whiteSpace: 'pre-wrap' }} data-testid="acceptance-criteria">
          {d.acceptance_criteria}
        </Typography.Paragraph>
        {d.arbitration_id && (
          <Link to={`/arbitrations/${d.arbitration_id}`} data-testid="arbitration-link">
            查看仲裁
          </Link>
        )}
      </Card>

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
      {d.reject_reason && (
        <Alert
          type="error"
          showIcon
          data-testid="reject-reason"
          message="验收不通过的原因"
          description={<span style={{ whiteSpace: 'pre-wrap' }}>{d.reject_reason}</span>}
        />
      )}

      <BountyActions detail={d} />

      {!party && b.status !== 'open' && (
        <Typography.Text type="secondary" data-testid="card-only">
          提交记录和验收结果只有发起人和接单人能看到。
        </Typography.Text>
      )}

      {party && (
        <Card title={`提交记录（${d.submissions.length}）`} size="small">
          {d.submissions.length === 0 ? (
            <Empty description="还没有提交" />
          ) : (
            <Space direction="vertical" style={{ width: '100%' }}>
              {[...d.submissions]
                .sort((x, y) => y.seq - x.seq)
                .map((s) => (
                  <SubmissionItem key={s.id} s={s} />
                ))}
            </Space>
          )}
        </Card>
      )}

      {d.timeline.length > 0 && (
        <Card title="进度" size="small" data-testid="bounty-timeline">
          <Timeline
            items={d.timeline.map((t) => ({
              children: (
                <Space wrap>
                  <Typography.Text>{BOUNTY_STATUS_LABEL[t.to_status]}</Typography.Text>
                  <Typography.Text type="secondary">{timelineReason(t)}</Typography.Text>
                  <Typography.Text type="secondary">{formatTime(t.created_at)}</Typography.Text>
                </Space>
              ),
            }))}
          />
        </Card>
      )}
    </Space>
  );
}
