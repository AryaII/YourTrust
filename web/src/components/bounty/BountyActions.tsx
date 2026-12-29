import { Alert, Button, Card, Input, Popconfirm, Space, Typography } from 'antd';
import { useState } from 'react';
import type { components } from '../../api/schema';
import {
  REJECT_REASON_MAX,
  REJECT_REASON_MIN,
  rejectReasonError,
  rejectReasonLength,
  submissionsLeft,
} from '../../lib/bountyRules';
import { charLength } from '../../lib/claimRules';
import { formatTime } from '../../lib/time';
import { BountySubmitForm } from './BountySubmitForm';
import { useBountyAction, type ActionKind, type BountyAction } from './useBountyAction';

type BountyDetail = components['schemas']['BountyDetail'];
type Allowed = BountyDetail['allowed_actions'][number];

const DONE_TEXT: Record<ActionKind, string> = {
  take: '接单成功，请在截止前提交证据',
  cancel: '悬赏已取消，赏金和补偿金已退回',
  submit: '证据已提交，等待 AI 初审',
  accept: '已验收通过，赏金已结算给接单人',
  reject: '已提交验收不通过，等待接单人回应',
  accept_result: '已接受结果，赏金退回发起人',
  request_arbitration: '已申请仲裁',
  rate: '评价已提交',
};

/**
 * The actions of one viewer on one bounty (spec 13.4 状态与权限, FR-BT-10): only what the server lists in
 * `allowed_actions` is shown, so the poster never sees the taker's buttons and the other way round; the server
 * still answers 403 for a call from the wrong side.
 *
 * - take (FR-BT-3): E49 「已被接走」, E50 how many points are missing, E51, E59, E60, `TAKER_EXCLUDED`,
 *   `BOUNTY_DEADLINE_PASSED` as the server words them.
 * - cancel (FR-BT-4, E2): only while 待接单; reward and hold return, the fee does not.
 * - submit (FR-BT-4, FR-BT-5): see `BountySubmitForm`.
 * - accept / reject (FR-BT-6): the reject reason needs 10 to 500 characters; under 10 the button is disabled and
 *   the count shows. E55: a 409 (the 48-hour job came first) shows the message and the page reads the bounty again.
 * - accept result / request arbitration (FR-BT-7).
 */
export function BountyActions({ detail }: { detail: BountyDetail }) {
  const id = detail.bounty.id;
  const { run, busy } = useBountyAction(id);
  const [alert, setAlert] = useState<{ type: 'success' | 'error'; text: string } | null>(null);
  const [reason, setReason] = useState('');
  const [rejecting, setRejecting] = useState(false);
  const can = (a: Allowed) => detail.allowed_actions.includes(a);
  /** A UTrust AI bounty has no compensation hold (`hold_state` none). */
  const hasHold = detail.hold_state !== 'none';

  const act = async (a: BountyAction) => {
    setAlert(null);
    const r = await run(a);
    if (r.ok) {
      setAlert({
        type: 'success',
        text: a.kind === 'cancel' && !hasHold ? '悬赏已取消，赏金已退回' : DONE_TEXT[a.kind],
      });
      if (a.kind === 'reject') {
        setReason('');
        setRejecting(false);
      }
    } else if (r.failure.text && !(a.kind === 'submit' && r.failure.error.fields.length)) {
      setAlert({ type: 'error', text: r.failure.text });
    }
    return r;
  };

  const confirmButton = (kind: ActionKind, label: string, title: string, primary = false, danger = false) => (
    <Popconfirm
      title={title}
      okText="确定"
      cancelText="再想想"
      disabled={busy !== null}
      onConfirm={() => act({ kind } as BountyAction)}
    >
      <Button
        type={primary ? 'primary' : 'default'}
        danger={danger}
        loading={busy === kind}
        disabled={busy !== null && busy !== kind}
      >
        {label}
      </Button>
    </Popconfirm>
  );

  const reasonLen = rejectReasonLength(reason);
  const reasonError = reason ? rejectReasonError(reason) : null;
  const due = detail.due_at ? formatTime(detail.due_at) : null;

  const buttons = (
    <Space wrap>
      {can('take') && confirmButton('take', '接单', '接单后请在截止时间前提交证据，确定接单？', true)}
      {can('cancel') &&
        confirmButton(
          'cancel',
          '取消悬赏',
          hasHold
            ? '取消后赏金和补偿金退回，发布费不退。确定取消？'
            : '取消后赏金退回，发布费不退。确定取消？',
          false,
          true,
        )}
      {can('accept') && confirmButton('accept', '验收通过', '验收通过后赏金结算给接单人，确定通过？', true)}
      {can('reject') && !rejecting && (
        <Button danger disabled={busy !== null} onClick={() => setRejecting(true)}>
          验收不通过
        </Button>
      )}
      {can('accept_result') &&
        confirmButton('accept_result', '接受结果', '接受后赏金退回发起人，确定接受？', true)}
      {can('request_arbitration') &&
        confirmButton(
          'request_arbitration',
          '申请仲裁',
          '申请后由 3 名仲裁员处理，每个悬赏只能申请一次。确定申请？',
        )}
    </Space>
  );

  const hasButtons = (
    ['take', 'cancel', 'accept', 'reject', 'accept_result', 'request_arbitration'] as const
  ).some(can);

  return (
    <Space direction="vertical" style={{ width: '100%' }} data-testid="bounty-actions">
      {(can('accept') || can('reject')) && due && (
        <Typography.Text type="warning" data-testid="due-hint">
          请在 {due} 前验收，逾期未操作视为通过并结算
        </Typography.Text>
      )}
      {(can('accept_result') || can('request_arbitration')) && due && (
        <Typography.Text type="warning" data-testid="due-hint">
          请在 {due} 前选择，逾期未回应视为接受结果
        </Typography.Text>
      )}
      {hasButtons && buttons}
      {/* Gone once the server no longer allows it (E55: the 48-hour job came first). */}
      {rejecting && can('reject') && (
        <Card size="small" title="如果验收不通过，请写明原因（接单人会看到）" data-testid="reject-form">
          <Input.TextArea
            aria-label="不通过原因"
            autoSize={{ minRows: 3 }}
            count={{ max: REJECT_REASON_MAX, strategy: charLength }}
            value={reason}
            placeholder={`说明证据哪里不满足验收标准，${REJECT_REASON_MIN} 到 ${REJECT_REASON_MAX} 个字`}
            onChange={(e) => setReason(e.target.value)}
          />
          <Typography.Text type={reasonError ? 'danger' : 'secondary'} data-testid="reason-count">
            已输入 {reasonLen} 字{reasonLen < REJECT_REASON_MIN ? `，至少 ${REJECT_REASON_MIN} 字` : ''}
          </Typography.Text>
          <Space style={{ display: 'flex', marginTop: 8 }}>
            <Button
              type="primary"
              danger
              loading={busy === 'reject'}
              disabled={
                reasonError !== null || reasonLen < REJECT_REASON_MIN || (busy !== null && busy !== 'reject')
              }
              onClick={() => void act({ kind: 'reject', body: { reason: reason.trim() } })}
            >
              提交不通过
            </Button>
            <Button disabled={busy !== null} onClick={() => setRejecting(false)}>
              取消
            </Button>
          </Space>
        </Card>
      )}
      {can('submit') && (
        <BountySubmitForm run={act} submitting={busy === 'submit'} left={submissionsLeft(detail)} />
      )}
      {alert && <Alert type={alert.type} showIcon message={alert.text} data-testid="action-alert" />}
    </Space>
  );
}
