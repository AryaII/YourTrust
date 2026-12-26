import type { ReactNode } from 'react';
import { Button, Flex, Typography, theme } from 'antd';
import { useNavigate } from 'react-router-dom';
import { authHref } from '../../auth/redirect';

type AuthPage = 'login' | 'register';

const TABS: { page: AuthPage; label: string }[] = [
  { page: 'login', label: '登录' },
  { page: 'register', label: '注册' },
];

/**
 * The frame of `/login` and `/register`, laid out as the owner's prototype `docs/prototype/Login.dc.html`: on the
 * left 「先看证据，再下判断」 and what a guest can do; on the right the 登录 / 注册 switch and the form. The switch
 * changes the route and keeps `?redirect=`, so both pages stay separate routes. What the prototype shows and the
 * contract lacks (verification code, agreement box, password reset, success panel, admin entry) is not built
 * (CI-D-008).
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

  return (
    <Flex
      wrap
      justify="center"
      gap={token.marginXXL}
      style={{ padding: `${token.paddingXL}px ${token.padding}px` }}
      data-testid="auth-frame"
    >
      <Flex vertical gap={token.marginSM} style={{ width: 420, maxWidth: '100%' }} data-testid="auth-intro">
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
      <Flex vertical gap={token.marginSM} style={{ width: 460, maxWidth: '100%' }}>
        <Flex gap={token.marginXS} role="group" aria-label="登录或注册" data-testid="auth-switch">
          {TABS.map((t) => (
            <Button
              key={t.page}
              size="large"
              type={t.page === page ? 'primary' : 'default'}
              aria-current={t.page === page ? 'page' : undefined}
              onClick={() => {
                if (t.page !== page) navigate(authHref(t.page, target));
              }}
            >
              {t.label}
            </Button>
          ))}
        </Flex>
        {children}
      </Flex>
    </Flex>
  );
}
