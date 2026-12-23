import { useEffect, useState } from 'react';
import { Alert, Empty, List, Spin, Tag, Typography } from 'antd';
import { errorText, type Api, type UiError } from '../api/http';
import type { Evidence } from '../api/types';
import { webUrl } from '../shared/config';
import { STANCE_LABEL, isHttpUrl } from './labels';

/** 13.1 事实证据: 3 items per claim, newest first; fewer shows what there is; none shows 「暂无证据」 and an entry. */
export const EVIDENCE_SHOWN = 3;

type State = { kind: 'loading' } | { kind: 'error'; error: UiError } | { kind: 'ok'; items: Evidence[] };

/**
 * The evidence of one claim (FR-PL-2). Only evidence: no vote count, no percentage, no AI summary. Text from users
 * is rendered as plain text.
 */
export function EvidenceList({ api, claimId }: { api: Api; claimId: string }) {
  const [state, setState] = useState<State>({ kind: 'loading' });

  useEffect(() => {
    let live = true;
    void api
      .GET('/api/v1/claims/{claim_id}/evidences', {
        path: { claim_id: claimId },
        query: { page: 1, page_size: EVIDENCE_SHOWN },
      })
      .then((r) => {
        if (!live) return;
        if (r.error) setState({ kind: 'error', error: r.error });
        else
          setState({
            kind: 'ok',
            items: r.data.items.filter((e) => e.status === 'active').slice(0, EVIDENCE_SHOWN),
          });
      });
    return () => {
      live = false;
    };
  }, [api, claimId]);

  if (state.kind === 'loading') return <Spin size="small" />;
  if (state.kind === 'error') return <Alert type="warning" showIcon message={errorText(state.error)} />;
  if (state.items.length === 0) {
    return (
      <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="暂无证据">
        <Typography.Link href={webUrl.claim(claimId)} target="_blank" rel="noreferrer">
          补充证据
        </Typography.Link>
      </Empty>
    );
  }
  return (
    <List
      size="small"
      dataSource={state.items}
      renderItem={(e) => (
        <List.Item key={e.id} data-testid="evidence-item">
          <div style={{ width: '100%' }}>
            <Tag color={e.stance === 'support' ? 'green' : 'red'}>{STANCE_LABEL[e.stance]}</Tag>
            <Typography.Text type="secondary">{e.author.nickname}</Typography.Text>
            <Typography.Paragraph style={{ margin: '4px 0 0' }} ellipsis={{ rows: 3 }}>
              {e.body}
            </Typography.Paragraph>
            {isHttpUrl(e.source_url) && (
              <Typography.Link href={e.source_url} target="_blank" rel="noreferrer nofollow" ellipsis>
                {e.source_url}
              </Typography.Link>
            )}
          </div>
        </List.Item>
      )}
    />
  );
}
