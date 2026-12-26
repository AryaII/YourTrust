import { useState } from 'react';
import { Alert, Button, Form, Input, Typography } from 'antd';
import type { Rule } from 'antd/es/form';
import { Navigate, useNavigate, useSearchParams } from 'react-router-dom';
import { api, session } from '../api/client';
import { networkError, toUiError } from '../api/errors';
import { applyFieldErrors } from '../auth/formErrors';
import { safeRedirect } from '../auth/redirect';
import { contactError, emailError, nicknameError, passwordError, phoneError } from '../auth/registerRules';
import { useSession } from '../auth/useSession';
import AuthFrame from '../components/auth/AuthFrame';

interface RegisterForm {
  nickname: string;
  email?: string;
  phone?: string;
  password: string;
}

const FIELDS = ['nickname', 'email', 'phone', 'password'] as const;

/** Wraps a registerRules check as an Ant Design rule. The password is not trimmed (spaces are characters). */
function rule(check: (v: string) => string | null, trim = true): Rule {
  return {
    validator: (_, v: string | undefined) => {
      const err = check(trim ? (v ?? '').trim() : (v ?? ''));
      return err ? Promise.reject(new Error(err)) : Promise.resolve();
    },
  };
}

/**
 * Route `/register` (FR-AC-1): nickname, email or phone, password. Rules are checked next to each field before
 * sending (E39); the server's EMAIL_TAKEN / PHONE_TAKEN (E37), NICKNAME_TAKEN (E38) and VALIDATION_FAILED
 * field errors are shown on their fields. Success signs the user in and goes back to `redirect` (spec 13.3).
 * Laid out as the prototype `Login.dc.html` (注册 tab). The contract has email and phone as two fields, so they stay
 * two; the prototype's verification code and agreement box are not in the contract (CI-D-008).
 */
export default function RegisterPage() {
  const [form] = Form.useForm<RegisterForm>();
  const [params] = useSearchParams();
  const navigate = useNavigate();
  const { status } = useSession();
  const [alert, setAlert] = useState<string | null>(null);
  const [submitting, setSubmitting] = useState(false);
  const target = safeRedirect(params.get('redirect'));

  if (status === 'user' && !submitting) return <Navigate to={target} replace />;

  const contactRule: Rule = ({ getFieldValue }) => ({
    validator: () => {
      const err = contactError(
        String(getFieldValue('email') ?? '').trim(),
        String(getFieldValue('phone') ?? '').trim(),
      );
      return err ? Promise.reject(new Error(err)) : Promise.resolve();
    },
  });

  const onFinish = async (v: RegisterForm) => {
    setAlert(null);
    setSubmitting(true);
    const email = v.email?.trim();
    const phone = v.phone?.trim();
    try {
      const { data, error, response } = await api.POST('/api/v1/auth/register', {
        body: {
          nickname: v.nickname.trim(),
          ...(email ? { email } : {}),
          ...(phone ? { phone } : {}),
          password: v.password,
          channel: 'web',
        },
      });
      if (data) {
        session.signIn(data);
        navigate(target, { replace: true });
        return;
      }
      setAlert(applyFieldErrors(form, toUiError(error, response), FIELDS));
    } catch {
      setAlert(networkError().message);
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <AuthFrame page="register" target={target}>
      <Form form={form} layout="vertical" onFinish={onFinish} requiredMark={false} size="large">
        <Form.Item name="nickname" label="昵称" rules={[rule(nicknameError)]}>
          <Input autoComplete="nickname" maxLength={20} />
        </Form.Item>
        <Form.Item
          name="email"
          label="邮箱"
          dependencies={['phone']}
          rules={[rule(emailError), contactRule]}
          extra="邮箱和手机号至少填写一个"
        >
          <Input autoComplete="email" maxLength={254} />
        </Form.Item>
        <Form.Item
          name="phone"
          label="手机号"
          dependencies={['email']}
          rules={[rule(phoneError), contactRule]}
        >
          <Input autoComplete="tel" maxLength={11} />
        </Form.Item>
        <Form.Item
          name="password"
          label="密码"
          rules={[rule(passwordError, false)]}
          extra="8 到 64 个字符，须同时包含字母和数字"
        >
          <Input.Password autoComplete="new-password" maxLength={64} />
        </Form.Item>
        <Button type="primary" htmlType="submit" block loading={submitting}>
          注册
        </Button>
      </Form>
      {alert && <Alert type="error" showIcon message={alert} data-testid="form-alert" />}
      {/* Login.dc.html v1.7 (CI-D-008 (3)): a plain line under the button area, no box. */}
      <Typography.Text type="secondary" data-testid="register-points-rule">
        积分不可提现，信誉分不能购买。
      </Typography.Text>
    </AuthFrame>
  );
}
