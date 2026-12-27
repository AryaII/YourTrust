import { Alert, Button, Typography } from 'antd';
import { errorText } from '../api/http';
import {
  JUDGE_CANDIDATES,
  MSG_JUDGE_DIFFERENT,
  MSG_JUDGE_UNAVAILABLE,
  MSG_JUDGE_UNSURE,
  judgeSameText,
  type JudgeOutcome,
} from '../lookup/judge';

export type JudgeState = { kind: 'idle' } | { kind: 'pending' } | Exclude<JudgeOutcome, { kind: 'login' }>;

/**
 * 「AI 帮我判断」 (FR-PL-6, E15; CI-D-011): the AI looks at the first 3 candidates and answers with one of three hints
 * and its reason. It is advice only: nothing is bound until the user clicks 「就是这条」. When the AI cannot be asked
 * (timeout, budget, 5xx, network) the button reads 「暂不可用」 until the next lookup; manual confirmation stays.
 */
export function JudgeBox({
  state,
  shown,
  onJudge,
}: {
  state: JudgeState;
  /** The candidate ids in the order the list shows them; 「第 N 条」 counts in this order. */
  shown: readonly string[];
  onJudge: () => void;
}) {
  const unavailable = state.kind === 'unavailable';
  return (
    <div data-testid="judge" style={{ display: 'flex', flexDirection: 'column', gap: 4 }}>
      <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
        <Button
          size="small"
          loading={state.kind === 'pending'}
          disabled={state.kind === 'pending' || state.kind === 'ok' || unavailable}
          onClick={onJudge}
        >
          {unavailable ? MSG_JUDGE_UNAVAILABLE : 'AI 帮我判断'}
        </Button>
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          {shown.length > JUDGE_CANDIDATES ? `AI 只看前 ${JUDGE_CANDIDATES} 条，` : ''}结果仅供参考
        </Typography.Text>
      </div>
      {state.kind === 'ok' && (
        <div role="status" style={{ display: 'flex', flexDirection: 'column' }}>
          <Typography.Text strong>{hint(state, shown)}</Typography.Text>
          {state.reason && <Typography.Text type="secondary">依据：{state.reason}</Typography.Text>}
        </div>
      )}
      {state.kind === 'error' && <Alert type="error" showIcon message={errorText(state.error)} />}
    </div>
  );
}

function hint(state: Extract<JudgeState, { kind: 'ok' }>, shown: readonly string[]): string {
  if (state.verdict === 'different') return MSG_JUDGE_DIFFERENT;
  const n = state.sameId === null ? -1 : shown.indexOf(state.sameId);
  return state.verdict === 'same' && n >= 0 ? judgeSameText(n + 1) : MSG_JUDGE_UNSURE;
}
