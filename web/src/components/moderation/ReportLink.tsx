import { Button } from 'antd';
import { useNavigate } from 'react-router-dom';
import { useRequireLogin, useSession } from '../../auth/useSession';
import { reportHref, type ReportState, type ReportTargetType } from '../../lib/moderation';

/**
 * The 「举报」 entry next to a claim, an evidence item or an opinion (FR-MD-1, `docs/prototype/Claim.dc.html`). A
 * guest gets the login prompt (reading stays open, reporting needs an account: PRD 13.2 状态与权限). A signed-in
 * reader opens the report page with the target in the URL and its text in the router state. `shown` is false where
 * the server does not list `report` for the claim, or on the reader's own item.
 */
export function ReportLink({
  type,
  id,
  text,
  label = '举报',
  strong = false,
  shown = true,
}: {
  type: ReportTargetType;
  id: string;
  text: string;
  label?: string;
  strong?: boolean;
  shown?: boolean;
}) {
  const { status } = useSession();
  const guard = useRequireLogin();
  const navigate = useNavigate();
  if (status === 'user' && !shown) return null;
  const state: ReportState = { text };
  return (
    <Button
      danger
      type={strong ? 'default' : 'text'}
      size={strong ? 'middle' : 'small'}
      disabled={status === 'loading'}
      data-testid={`report-${type}`}
      onClick={() => guard('other', () => navigate(reportHref(type, id), { state }))}
    >
      {label}
    </Button>
  );
}
