import { Card, Space, Spin, Tag, Typography } from 'antd';
import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { api } from '../../api/client';
import { unwrap } from '../../api/query';
import { useSession } from '../../auth/useSession';
import { BOUNTY_STATUS_COLOR, BOUNTY_STATUS_LABEL, MODE_LABEL } from '../../lib/bountyLabels';
import { bountyKey } from '../bounty/useBountyAction';
import { BountyEntry } from './BountyEntry';

/**
 * The prototype's 「悬赏核实」 box in the side column of the claim page. `ClaimDetail.bounty_ids` lists the open
 * and recent bounties of the claim; for a signed-in reader the first one is read (`getBounty`, which needs a
 * token) and shown as 「悬赏核实 · N 积分」, its acceptance criteria (the question the taker answers) and its
 * status. A guest sees how many bounties there are and a link (the bounty page asks for login). Below it,
 * 「发悬赏」 when the server allows it (FR-BT-1). The prototype's 「追加悬赏」 (adding points to a bounty) has no
 * operation in the contract (CI-C-008 (7)), so it is not offered. Nothing is shown when there is no bounty and
 * the reader may not publish one.
 */
export function BountyCard({
  claimId,
  bountyIds,
  canPublish,
}: {
  claimId: string;
  bountyIds: string[];
  canPublish: boolean;
}) {
  const { status } = useSession();
  const first = bountyIds[0];
  const bounty = useQuery({
    queryKey: bountyKey(first ?? ''),
    queryFn: () =>
      unwrap(api.GET('/api/v1/bounties/{bounty_id}', { params: { path: { bounty_id: first! } } })),
    enabled: status === 'user' && first !== undefined,
  });
  const entryShown = status === 'guest' || (status === 'user' && canPublish);
  if (!first && !entryShown) return null;

  const b = bounty.data?.bounty;
  let body;
  if (!first) {
    body = <Typography.Text type="secondary">还没有人悬赏核实这条说法</Typography.Text>;
  } else if (b) {
    body = (
      <>
        <Typography.Text strong data-testid="bounty-card-title">
          悬赏核实 · {b.reward} 积分
        </Typography.Text>
        {bounty.data?.acceptance_criteria && (
          <Typography.Paragraph style={{ whiteSpace: 'pre-wrap', marginBottom: 0 }}>
            {bounty.data.acceptance_criteria}
          </Typography.Paragraph>
        )}
        <Space wrap size={4}>
          <Tag color={BOUNTY_STATUS_COLOR[b.status]}>{BOUNTY_STATUS_LABEL[b.status]}</Tag>
          <Typography.Text type="secondary">{MODE_LABEL[b.mode]}</Typography.Text>
        </Space>
      </>
    );
  } else if (status === 'user' && bounty.isPending) {
    body = <Spin size="small" />;
  } else {
    body = <Typography.Text>这条说法有 {bountyIds.length} 个悬赏</Typography.Text>;
  }

  return (
    <Card size="small" data-testid="bounty-card">
      <Space direction="vertical" style={{ width: '100%' }}>
        {(!first || !b) && <Typography.Text strong>悬赏核实</Typography.Text>}
        {body}
        {first && (
          <Space wrap>
            <Link to={`/bounties/${first}`}>查看悬赏</Link>
            {bountyIds.length > 1 && (
              <Typography.Text type="secondary">共 {bountyIds.length} 个悬赏</Typography.Text>
            )}
          </Space>
        )}
        <BountyEntry claimId={claimId} allowed={canPublish} />
      </Space>
    </Card>
  );
}
