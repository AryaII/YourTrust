import type { CSSProperties, MouseEvent, ReactNode } from 'react';
import { Button, Flex, Typography, theme } from 'antd';
import { useNavigate } from 'react-router-dom';
import { authHref } from '../../auth/redirect';

type AuthPage = 'login' | 'register';

const TABS: { page: AuthPage; label: string }[] = [
  { page: 'login', label: '登录' },
  { page: 'register', label: '注册' },
];

/** Column widths of the prototype (420 px intro, 460 px form). The theme has no token for a column width. */
const INTRO_WIDTH = 420;
const FORM_WIDTH = 460;

/** Read by screen readers, not drawn (the prototype shows no heading over the form). */
const SCREEN_READER_ONLY: CSSProperties = {
  position: 'absolute',
  width: 1,
  height: 1,
  overflow: 'hidden',
  clip: 'rect(0 0 0 0)',
  whiteSpace: 'nowrap',
  margin: -1,
  padding: 0,
  border: 0,
};

/**
 * The frame of `/login` and `/register`, laid out as the owner's prototype `docs/prototype/Login.dc.html`: on the
 * left 「先看证据，再下判断」 and what a guest can do; on the right the 登录 / 注册 switch and the form. The switch
 * is a pair of links to the two routes and keeps `?redirect=` (same-site only, `authHref`), so both pages stay
 * separate routes and a link can be opened in a new tab. What the prototype shows and the contract lacks
 * (verification code, agreement box, password reset, success panel, admin entry) is not built (CI-D-008).
 */
export default function AuthFrame({
  page,
  target,
  children,
}: {
  page: AuthPage;
  target: string;
  children: ReactNode;
}) {
  const navigate = useNavigate();
  const { token } = theme.useToken();
  const title = TABS.find((t) => t.page === page)!.label;

  const follow = (e: MouseEvent<HTMLElement>, href: string, current: boolean) => {
    // A modified or middle click keeps the browser's own handling (new tab, new window).
    if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    if (!current) navigate(href);
  };

  return (
    <Flex
      wrap
      justify="center"
      gap={token.marginXXL}
      style={{ padding: `${token.paddingXL}px ${token.padding}px` }}
      data-testid="auth-frame"
    >
      <Flex
        vertical
        gap={token.marginSM}
        style={{ width: INTRO_WIDTH, maxWidth: '100%' }}
        data-testid="auth-intro"
      >
        <Typography.Title level={1} style={{ margin: 0 }}>
          先看证据，再下判断
        </Typography.Title>
        <Typography.Paragraph style={{ margin: 0 }}>
          有据是众包事实核查社区：每个说法都有来源、证据和评审，不靠转发数量定对错。
        </Typography.Paragraph>
        <div
          data-testid="auth-guest-note"
          style={{
            background: token.colorInfoBg,
            borderRadius: token.borderRadiusLG,
            padding: token.padding,
          }}
        >
          不登录也能浏览说法。投票、提交证据、发起悬赏、举报需要登录。
        </div>
        <Typography.Paragraph type="secondary" style={{ margin: 0 }}>
          实名认证和领域认证在登录后的「认证申请」页办理，不是注册的必填项。
        </Typography.Paragraph>
      </Flex>
      <section aria-labelledby="auth-form-title" style={{ width: FORM_WIDTH, maxWidth: '100%' }}>
        <h2 id="auth-form-title" style={SCREEN_READER_ONLY}>
          {title}
        </h2>
        <Flex vertical gap={token.marginSM}>
          <nav aria-label="登录或注册" data-testid="auth-switch">
            <Flex gap={token.marginXS}>
              {TABS.map((t) => {
                const current = t.page === page;
                const href = authHref(t.page, target);
                return (
                  <Button
                    key={t.page}
                    size="large"
                    type={current ? 'primary' : 'default'}
                    href={href}
                    aria-current={current ? 'page' : undefined}
                    onClick={(e) => follow(e, href, current)}
                  >
                    {t.label}
                  </Button>
                );
              })}
            </Flex>
          </nav>
          {children}
        </Flex>
      </section>
    </Flex>
  );
}
