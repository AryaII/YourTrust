import { Button } from 'antd';
import { useNavigate } from 'react-router-dom';
import { useRequireLogin, useSession } from '../../auth/useSession';

/**
 * 「发悬赏」 on the claim page (FR-BT-1): opens the publish form for this claim, when the server allows it
 * (`allowed_actions` has `create_bounty`; never on a folded claim). A guest gets the login prompt (trigger
 * `bounty`, FR-AC-8); nothing shows while the session is restoring.
 */
export function BountyEntry({ claimId, allowed }: { claimId: string; allowed: boolean }) {
  const { status } = useSession();
  const guard = useRequireLogin();
  const navigate = useNavigate();
  if (status === 'loading' || (status === 'user' && !allowed)) return null;
  return (
    <Button
      data-testid="bounty-entry"
      onClick={() =>
        guard('bounty', () =>
          navigate(`/bounties/new?claim_id=${encodeURIComponent(claimId)}&from=claim_page`),
        )
      }
    >
      发悬赏
    </Button>
  );
}
