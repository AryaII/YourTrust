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
  return (
    <Card size="small" data-testid="start-claim">
      <Typography.Paragraph type="secondary">{hint}</Typography.Paragraph>
      <StartClaimButton title={title} sourceUrl={sourceUrl} />
    </Card>
  );
}

/** The 「发起核实」 button alone (hot list header); same login rule as {@link StartClaimEntry}. */
export function StartClaimButton({ title, sourceUrl }: { title?: string; sourceUrl?: string }) {
  const navigate = useNavigate();
  const guard = useRequireLogin();
  return (
    <Button
      type="primary"
      onClick={() => guard('create_claim', () => navigate(createClaimHref({ title, sourceUrl })))}
    >
      发起核实
    </Button>
  );
}
