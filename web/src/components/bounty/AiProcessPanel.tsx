import { Space, Typography, theme as antTheme } from 'antd';
import type { components } from '../../api/schema';
import {
  droppedCount,
  droppedText,
  dropReasonText,
  durationText,
  stoppedByText,
} from '../../lib/bountyLabels';

type AiProcess = components['schemas']['AiProcess'];

/**
 * 「AI 核实过程」 on a submission made by UTrust AI (FR-BT-11). Counts and reasons only. Every URL is untrusted text
 * (CI-D-015 (6): a dropped source can be an attacker's address), so it is rendered as plain text, never as a link.
 */
export function AiProcessPanel({ p }: { p: AiProcess }) {
  const { token } = antTheme.useToken();
  const dropped = droppedCount(p);
  const listed = p.sources_dropped.length;
  return (
    <div
      role="group"
      aria-label="AI 核实过程"
      data-testid="ai-process"
      style={{
        background: token.colorFillQuaternary,
        borderRadius: token.borderRadius,
        padding: token.paddingSM,
      }}
    >
      <Space direction="vertical" size={4} style={{ width: '100%' }}>
        <Typography.Text strong>AI 核实过程</Typography.Text>
        <Typography.Text data-testid="ai-process-counts">
          {`搜索 ${p.searches} 次 · 阅读 ${p.sources_read} 个来源 · 采用 ${p.sources_used} 个 · 放弃 ${droppedText(p)}`}
        </Typography.Text>
        {p.sources_dropped.length > 0 && (
          <div data-testid="ai-process-dropped">
            <Typography.Text type="secondary">
              {dropped.n > listed ? `放弃的来源（列出其中 ${listed} 个）：` : '放弃的来源：'}
            </Typography.Text>
            <ul style={{ margin: 0 }}>
              {p.sources_dropped.map((d, i) => (
                <li key={i}>
                  <Typography.Text style={{ wordBreak: 'break-all' }}>{d.url}</Typography.Text>
                  <Typography.Text type="secondary">{`（${dropReasonText(d.reason)}）`}</Typography.Text>
                </li>
              ))}
            </ul>
          </div>
        )}
        <Typography.Text data-testid="ai-process-end">
          {`结束方式：${stoppedByText(p.stopped_by)} · 用时 ${durationText(p.duration_ms)}`}
        </Typography.Text>
        <Typography.Text type="secondary">
          AI 只整理证据，不替你验收。完整执行轨迹仅管理员可见。
        </Typography.Text>
      </Space>
    </div>
  );
}
