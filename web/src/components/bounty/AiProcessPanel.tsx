import { Space, Typography, theme as antTheme } from 'antd';
import type { components } from '../../api/schema';

type AiProcess = components['schemas']['AiProcess'];
type DropReason = AiProcess['sources_dropped'][number]['reason'];

/** Why the verifier dropped a source, in the words of the owner's Update (2026-12-28, 2). */
export const DROP_REASON_LABEL: Record<DropReason, string> = {
  unreachable: '无法打开',
  irrelevant: '与问题无关',
  not_grounded: '内容对不上',
  duplicate: '重复',
  low_quality: '质量低',
};

/** How the run ended (`AiProcess.stopped_by`). */
export const STOPPED_BY_LABEL: Record<AiProcess['stopped_by'], string> = {
  finished: '正常完成',
  step_limit: '达到步数上限后停止',
  budget: '达到费用上限后停止',
  timeout: '超时停止',
};

/** `duration_ms` in words: 「不到 1 秒」, 「42 秒」, 「2 分 5 秒」 (whole seconds, rounded down). */
export function durationText(ms: number): string {
  const s = Math.floor(ms / 1000);
  if (s < 1) return '不到 1 秒';
  if (s < 60) return `${s} 秒`;
  const rest = s % 60;
  return rest === 0 ? `${Math.floor(s / 60)} 分` : `${Math.floor(s / 60)} 分 ${rest} 秒`;
}

/**
 * 「AI 核实过程」 on a submission made by UTrust AI (FR-BT-11). Counts and reasons only. Every URL is untrusted text
 * (CI-D-015 (6): a dropped source can be an attacker's address), so it is rendered as plain text, never as a link.
 */
export function AiProcessPanel({ p }: { p: AiProcess }) {
  const { token } = antTheme.useToken();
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
          {`搜索 ${p.searches} 次 · 阅读 ${p.sources_read} 个来源 · 采用 ${p.sources_used} 个 · 放弃 ${p.sources_dropped.length} 个`}
        </Typography.Text>
        {p.sources_dropped.length > 0 && (
          <div data-testid="ai-process-dropped">
            <Typography.Text type="secondary">放弃的来源：</Typography.Text>
            <ul style={{ margin: 0 }}>
              {p.sources_dropped.map((d, i) => (
                <li key={i}>
                  <Typography.Text style={{ wordBreak: 'break-all' }}>{d.url}</Typography.Text>
                  <Typography.Text type="secondary">{`（${DROP_REASON_LABEL[d.reason]}）`}</Typography.Text>
                </li>
              ))}
            </ul>
          </div>
        )}
        <Typography.Text data-testid="ai-process-end">
          {`结束方式：${STOPPED_BY_LABEL[p.stopped_by]} · 用时 ${durationText(p.duration_ms)}`}
        </Typography.Text>
        <Typography.Text type="secondary">
          AI 只整理证据，不替你验收。完整执行轨迹仅管理员可见。
        </Typography.Text>
      </Space>
    </div>
  );
}
