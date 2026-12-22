import { Button, Card, Typography } from 'antd';
import { useNavigate } from 'react-router-dom';
import { useRequireLogin } from '../auth/useSession';
import { createClaimHref } from '../lib/claimRules';

/**
 * 「发起核实」 (FR-CL-2: no result → guide the user to start a verification). A guest gets the login prompt
 * (FR-AC-8, trigger `create_claim`) and no request is sent.
 */
export function StartClaimEntry({
  title,
  sourceUrl,
  hint = '没找到想要的说法？',
}: {
  title?: string;
  sourceUrl?: string;
  hint?: string;
}) {
  const navigate = useNavigate();
  const guard = useRequireLogin();
  return (
    <Card size="small" data-testid="start-claim">
      <Typography.Paragraph type="secondary">{hint}</Typography.Paragraph>
      <Button
        type="primary"
        onClick={() => guard('create_claim', () => navigate(createClaimHref({ title, sourceUrl })))}
      >
        发起核实
      </Button>
    </Card>
  );
}
