import { useRef, useState } from 'react';
import { Alert, Button, Card, Checkbox, Form, Input, Typography } from 'antd';
import { Navigate, useNavigate, useSearchParams } from 'react-router-dom';
import { adminApi, adminSession, useAdminSession, useAdminSessionInit } from '../../admin/client';
import { safeAdminRedirect } from '../../admin/menu';
import type { AdminSignOutReason } from '../../admin/adminSession';
import { errorText, networkError, toUiError } from '../../api/errors';

interface Step1Form {
  account: string;
  password: string;
}

interface Step2Form {
  code: string;
  trust_device?: boolean;
}

interface Challenge {
  id: string;
  deviceTrusted: boolean;
}

const SIGNED_OUT: Record<AdminSignOutReason, string | null> = {
  logout: null,
  'other-tab': '你已在其他页面退出后台',
  expired: '后台登录已过期，请重新登录',
  forbidden: '这个账号已没有后台角色',
  banned: '账号已被封禁',
};

const UNTRUSTED_NOTE =
  '后台只能在受信任的设备上登录。确认这是你自己的设备后，勾选「信任这台设备」，再输入一个新的验证码。';
const NEW_DEVICE_NOTE =
  '这台设备还不是受信任设备：勾选「信任这台设备」才能登录，公共电脑请不要勾选，也不要登录后台。';

/**
 * Route `/admin/login` (CI-A-035 (2)): two steps, always. Step 1 `adminLogin` (account and password) answers a
 * challenge and whether this device is trusted; step 2 `adminVerify2fa` takes the 6-digit code of the
 * authenticator app and, on a device that is not trusted yet, 「信任这台设备」. Without it such a device gets 403
 * `UNTRUSTED_DEVICE`, explained here. Cookie mode (`X-YT-Client: web`): the refresh and device tokens are cookies the
 * page never sees. The prototype has no admin screens; the layout is a plain Ant Design card (CI-A-038).
 */
export default function AdminLoginPage() {
  useAdminSessionInit();
  const state = useAdminSession();
  const navigate = useNavigate();
  const [params] = useSearchParams();
  const target = safeAdminRedirect(params.get('redirect'));
  const [step1] = Form.useForm<Step1Form>();
  const [step2] = Form.useForm<Step2Form>();
  const [challenge, setChallenge] = useState<Challenge | null>(null);
  const [alert, setAlert] = useState<string | null>(null);
  const [untrusted, setUntrusted] = useState(false);
  const [busy, setBusy] = useState(false);
  const inFlight = useRef(false);
  const reason = adminSession.signOutReason();
  const notice = reason ? SIGNED_OUT[reason] : null;

  if (state.status === 'admin' && !busy) return <Navigate to={target} replace />;

  const submit1 = async (v: Step1Form) => {
    if (inFlight.current) return;
    inFlight.current = true;
    setBusy(true);
    setAlert(null);
    try {
      const { data, error, response } = await adminApi.POST('/admin/api/v1/auth/login', {
        body: { account: v.account.trim(), password: v.password },
      });
      if (data) {
        setChallenge({ id: data.challenge_id, deviceTrusted: data.device_trusted });
        setUntrusted(false);
        return;
      }
      setAlert(errorText(toUiError(error, response)));
    } catch {
      setAlert(networkError().message);
    } finally {
      inFlight.current = false;
      setBusy(false);
    }
  };

  const submit2 = async (v: Step2Form) => {
    if (!challenge || inFlight.current) return;
    inFlight.current = true;
    setBusy(true);
    setAlert(null);
    try {
      const { data, error, response } = await adminApi.POST('/admin/api/v1/auth/verify-2fa', {
        body: {
          challenge_id: challenge.id,
          code: v.code,
          ...(challenge.deviceTrusted ? {} : { trust_device: v.trust_device === true }),
        },
      });
      if (data) {
        adminSession.signIn(data);
        navigate(target, { replace: true });
        return;
      }
      const e = toUiError(error, response);
      step2.setFieldValue('code', '');
      if (e.code === 'UNTRUSTED_DEVICE') {
        setUntrusted(true);
        return;
      }
      if (e.code === 'UNAUTHENTICATED') {
        // The challenge is unknown, over 5 minutes old or ended after 5 wrong codes: start again at step 1.
        step2.resetFields();
        setChallenge(null);
        setAlert('验证已失效，请重新输入账号和密码');
        return;
      }
      setAlert(errorText(e));
    } catch {
      setAlert(networkError().message);
    } finally {
      inFlight.current = false;
      setBusy(false);
    }
  };

  return (
    <div style={{ minHeight: '100vh', display: 'flex', alignItems: 'center', justifyContent: 'center' }}>
      <Card title="有据 · 后台登录" style={{ width: 380 }} data-testid="admin-login">
        {notice && !challenge && (
          <Alert
            type="warning"
            showIcon
            message={notice}
            style={{ marginBottom: 16 }}
            data-testid="admin-notice"
          />
        )}
        {!challenge ? (
          // Distinct keys: a Form binds its `form` instance on mount only, so the two steps must not share one.
          <Form
            key="step1"
            form={step1}
            layout="vertical"
            onFinish={submit1}
            requiredMark={false}
            data-testid="admin-step1"
          >
            <Form.Item
              name="account"
              label="邮箱或手机号"
              rules={[{ required: true, whitespace: true, message: '请输入邮箱或手机号' }]}
            >
              <Input autoComplete="username" maxLength={254} />
            </Form.Item>
            <Form.Item name="password" label="密码" rules={[{ required: true, message: '请输入密码' }]}>
              <Input.Password autoComplete="current-password" maxLength={64} />
            </Form.Item>
            <Button type="primary" htmlType="submit" block loading={busy}>
              下一步
            </Button>
          </Form>
        ) : (
          <Form
            key="step2"
            form={step2}
            layout="vertical"
            onFinish={submit2}
            requiredMark={false}
            data-testid="admin-step2"
          >
            <Typography.Paragraph type="secondary">
              每次登录后台都要输入身份验证器上的 6 位验证码。
            </Typography.Paragraph>
            {challenge.deviceTrusted ? (
              <Typography.Paragraph data-testid="device-trusted">这台设备已受信任。</Typography.Paragraph>
            ) : (
              !untrusted && (
                <Alert
                  type="info"
                  showIcon
                  message={NEW_DEVICE_NOTE}
                  style={{ marginBottom: 16 }}
                  data-testid="device-new"
                />
              )
            )}
            {untrusted && (
              <Alert
                type="warning"
                showIcon
                message="设备未被信任"
                description={UNTRUSTED_NOTE}
                style={{ marginBottom: 16 }}
                data-testid="untrusted-device"
              />
            )}
            <Form.Item
              name="code"
              label="验证码"
              rules={[
                { required: true, message: '请输入 6 位验证码' },
                { pattern: /^[0-9]{6}$/, message: '验证码是 6 位数字' },
              ]}
            >
              <Input inputMode="numeric" autoComplete="one-time-code" maxLength={6} />
            </Form.Item>
            {!challenge.deviceTrusted && (
              <Form.Item name="trust_device" valuePropName="checked">
                <Checkbox data-testid="trust-device">信任这台设备</Checkbox>
              </Form.Item>
            )}
            <Button type="primary" htmlType="submit" block loading={busy}>
              登录
            </Button>
            <Button
              type="link"
              block
              onClick={() => {
                step2.resetFields();
                setChallenge(null);
                setAlert(null);
              }}
            >
              返回上一步
            </Button>
          </Form>
        )}
        {alert && (
          <Alert type="error" showIcon message={alert} data-testid="form-alert" style={{ marginTop: 16 }} />
        )}
      </Card>
    </div>
  );
}
