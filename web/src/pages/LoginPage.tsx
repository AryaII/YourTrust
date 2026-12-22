import { useState } from 'react';
import { Alert, Button, Card, Form, Input, Typography } from 'antd';
import { Link, Navigate, useNavigate, useSearchParams } from 'react-router-dom';
import { api, session } from '../api/client';
import { networkError, toUiError } from '../api/errors';
import { applyFieldErrors } from '../auth/formErrors';
import { authHref, safeRedirect } from '../auth/redirect';
import { useSession } from '../auth/useSession';

interface LoginForm {
  account: string;
  password: string;
}

/**
 * Route `/login` (FR-AC-1). Account is an email or a phone number. Errors: INVALID_CREDENTIALS, LOGIN_LOCKED
 * (E40, 429 with Retry-After), ACCOUNT_BANNED (E41), RATE_LIMITED. After login the user goes back to `redirect`.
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
    <Card style={{ maxWidth: 420, margin: '48px auto' }}>
      <Typography.Title level={3}>登录</Typography.Title>
      {alert && (
        <Alert type="error" showIcon message={alert} style={{ marginBottom: 16 }} data-testid="form-alert" />
      )}
      <Form form={form} layout="vertical" onFinish={onFinish} requiredMark={false}>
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
        <Button type="primary" htmlType="submit" block loading={submitting}>
          登录
        </Button>
      </Form>
      <Typography.Paragraph style={{ marginTop: 16 }}>
        还没有账号？<Link to={authHref('register', target)}>注册</Link>
      </Typography.Paragraph>
    </Card>
  );
}
