import { useState } from 'react';
import { Alert, Button, Form, Input } from 'antd';
import { Navigate, useNavigate, useSearchParams } from 'react-router-dom';
import { api, session } from '../api/client';
import { networkError, toUiError } from '../api/errors';
import { applyFieldErrors } from '../auth/formErrors';
import { safeRedirect } from '../auth/redirect';
import { useSession } from '../auth/useSession';
import AuthFrame from '../components/auth/AuthFrame';

interface LoginForm {
  account: string;
  password: string;
}

/**
 * Route `/login` (FR-AC-1). Account is an email or a phone number. Errors: INVALID_CREDENTIALS, LOGIN_LOCKED
 * (E40, 429 with Retry-After), ACCOUNT_BANNED (E41), RATE_LIMITED. After login the user goes back to `redirect`.
 * Laid out as the prototype `Login.dc.html` (登录 tab): the frame, the two fields, 登录, then the error under it.
 */
export default function LoginPage() {
  const [form] = Form.useForm<LoginForm>();
  const [params] = useSearchParams();
  const navigate = useNavigate();
  const { status } = useSession();
  const [alert, setAlert] = useState<string | null>(null);
  const [submitting, setSubmitting] = useState(false);
  const target = safeRedirect(params.get('redirect'));

  if (status === 'user' && !submitting) return <Navigate to={target} replace />;

  const onFinish = async (v: LoginForm) => {
    setAlert(null);
    setSubmitting(true);
    try {
      const { data, error, response } = await api.POST('/api/v1/auth/login', {
        body: { account: v.account.trim(), password: v.password },
      });
      if (data) {
        session.signIn(data);
        navigate(target, { replace: true });
        return;
      }
      setAlert(applyFieldErrors(form, toUiError(error, response), ['account', 'password']));
    } catch {
      setAlert(networkError().message);
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <AuthFrame page="login" target={target}>
      <Form form={form} layout="vertical" onFinish={onFinish} requiredMark={false} size="large">
        <Form.Item
          name="account"
          label="邮箱或手机号"
          rules={[{ required: true, whitespace: true, message: '请输入邮箱或手机号' }]}
        >
          <Input autoComplete="username" maxLength={254} />
        </Form.Item>
        <Form.Item
          name="password"
          label="密码"
          rules={[{ required: true, message: '请输入密码' }]}
          extra="至少 8 位"
        >
          <Input.Password autoComplete="current-password" maxLength={64} />
        </Form.Item>
        <Button type="primary" htmlType="submit" block loading={submitting}>
          登录
        </Button>
      </Form>
      {alert && <Alert type="error" showIcon message={alert} data-testid="form-alert" />}
    </AuthFrame>
  );
}
