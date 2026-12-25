import { Button, Typography, theme } from 'antd';
import { useNavigate } from 'react-router-dom';
import { useRequireLogin } from '../auth/useSession';
import { createClaimHref } from '../lib/claimRules';

/**
 * The guide box of the home page's side column (`docs/prototype/Home.dc.html`) with 「发起核实」 (FR-CL-2: no
 * result → guide the user to start a verification). By default 「想查的说法不在这里？」; after a search that found
 * nothing (`noMatch`) it is outlined and reads 「没找到？发起一次核实」, carrying the keyword as the draft title or
 * the URL as the source. A guest gets the login prompt (FR-AC-8, trigger `create_claim`) and no request is sent.
 */
export function StartClaimEntry({
  title,
  sourceUrl,
  noMatch = false,
}: {
  title?: string;
  sourceUrl?: string;
  noMatch?: boolean;
}) {
  const { token } = theme.useToken();
  const text = !noMatch
    ? '粘贴说法和线索，发起核实或悬赏。'
    : sourceUrl
      ? '为这个网页发起一次核实，网址会一并带上，相关网页之后会自动关联过来。'
      : `把“${title ?? ''}”提交为新说法，相关网页之后会自动关联过来。`;
  return (
    <section
      data-testid="start-claim"
      data-highlight={noMatch ? 'true' : undefined}
      style={{
        borderRadius: 10,
        padding: 16,
        display: 'flex',
        flexDirection: 'column',
        gap: 8,
        ...(noMatch
          ? { border: `2px solid ${token.colorPrimary}`, background: token.colorPrimaryBg }
          : { border: `1px solid ${token.colorBorder}` }),
      }}
    >
      <Typography.Text strong>{noMatch ? '没找到？发起一次核实' : '想查的说法不在这里？'}</Typography.Text>
      <Typography.Text>{text}</Typography.Text>
      <StartClaimButton title={title} sourceUrl={sourceUrl} block />
    </section>
  );
}

/** The 「发起核实」 button alone; same login rule as {@link StartClaimEntry}. */
export function StartClaimButton({
  title,
  sourceUrl,
  block,
}: {
  title?: string;
  sourceUrl?: string;
  block?: boolean;
}) {
  const navigate = useNavigate();
  const guard = useRequireLogin();
  return (
    <Button
      type="primary"
      size="large"
      block={block}
      onClick={() => guard('create_claim', () => navigate(createClaimHref({ title, sourceUrl })))}
    >
      发起核实
    </Button>
  );
}
