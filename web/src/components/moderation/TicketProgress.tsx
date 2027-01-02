import { Space, Steps, Tag, Typography } from 'antd';
import type { components } from '../../api/schema';
import { KIND_LABEL, STAGES, STATUS_LABEL, stageIndex } from '../../lib/moderation';
import { formatTime } from '../../lib/time';

type TicketView = components['schemas']['TicketView'];

/**
 * FR-MD-3: one ticket's progress, 已提交 → AI 初筛 → 人工审核 → 处理结果 → 结案 (`TicketView.stage`), with the
 * time it was submitted and the time it is due (the contract has no time per step, CI-C-021 (4)). The summary and
 * the result are the server's text, shown as plain text.
 */
export function TicketProgress({ t, compact = false }: { t: TicketView; compact?: boolean }) {
  const current = stageIndex(t.stage);
  const closed = t.stage === 'closed';
  const status = STATUS_LABEL[t.status];
  return (
    <Space direction="vertical" size={6} style={{ width: '100%' }} data-testid="ticket-progress">
      {!compact && (
        <Space wrap size={8}>
          <Tag>{KIND_LABEL[t.kind] ?? t.kind}</Tag>
          <Typography.Text strong style={{ whiteSpace: 'pre-wrap' }}>
            {t.summary}
          </Typography.Text>
          <Tag color={status?.color}>{status?.text ?? t.status}</Tag>
        </Space>
      )}
      <Steps
        size="small"
        current={current}
        status={closed ? 'finish' : 'process'}
        data-testid="ticket-steps"
        data-stage={t.stage}
        items={STAGES.map((s) => ({ title: s.label }))}
      />
      <Typography.Text type="secondary" data-testid="ticket-times">
        {`编号 ${t.id} · 提交于 ${formatTime(t.created_at)}`}
        {t.stage !== 'closed' && t.status !== 'done' ? ` · 处理时限 ${formatTime(t.due_at)}` : ''}
      </Typography.Text>
      {t.result && (
        <Typography.Paragraph style={{ whiteSpace: 'pre-wrap', marginBottom: 0 }} data-testid="ticket-result">
          {`处理结果：${t.result}`}
        </Typography.Paragraph>
      )}
    </Space>
  );
}
