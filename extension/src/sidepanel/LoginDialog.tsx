import { useState } from 'react';
import { Alert, Button, Form, Input, Modal, Typography } from 'antd';
import { errorText, type UiError } from '../api/http';
import type { ExtSession } from '../auth/session';
import { webUrl } from '../shared/config';

/** The guest prompt (FR-AC-8, E14) and the login form of the panel (FR-AC-1). */
export const LOGIN_PROMPT = '完整功能请登录';

export function LoginDialog({
  open,
  prompted,
  session,
  onClose,
}: {
  open: boolean;
  /** true when a guest action opened it: show 「完整功能请登录」. */
  prompted: boolean;
  session: ExtSession;
  onClose: () => void;
}) {
  const [form] = Form.useForm<{ account: string; password: string }>();
  const [error, setError] = useState<UiError | null>(null);
  const [busy, setBusy] = useState(false);
  // Every opening starts clean: no message from the last attempt (review 7).
  const [wasOpen, setWasOpen] = useState(open);
  if (open !== wasOpen) {
    setWasOpen(open);
    if (open) setError(null);
  }

  async function submit(v: { account: string; password: string }) {
    setBusy(true);
    setError(null);
    const e = await session.login(v.account.trim(), v.password);
    setBusy(false);
    if (e) {
      setError(e);
      return;
    }
    form.resetFields();
    onClose();
  }

  return (
    <Modal open={open} title="登录" footer={null} onCancel={onClose} destroyOnClose>
      {prompted && <Alert style={{ marginBottom: 12 }} type="info" showIcon message={LOGIN_PROMPT} />}
      {error && <Alert style={{ marginBottom: 12 }} type="error" showIcon message={errorText(error)} />}
      <Form form={form} layout="vertical" onFinish={submit} requiredMark={false}>
        <Form.Item
          label="邮箱或手机号"
          name="account"
          rules={[{ required: true, whitespace: true, message: '请输入邮箱或手机号' }]}
        >
          <Input autoComplete="username" />
        </Form.Item>
        <Form.Item label="密码" name="password" rules={[{ required: true, message: '请输入密码' }]}>
          <Input.Password autoComplete="current-password" maxLength={64} />
        </Form.Item>
        <Button type="primary" htmlType="submit" loading={busy} block>
          登录
        </Button>
      </Form>
      <Typography.Paragraph style={{ marginTop: 12, marginBottom: 0 }}>
        还没有账号？
        <Typography.Link href={webUrl.register()} target="_blank" rel="noreferrer">
          去网站注册
        </Typography.Link>
      </Typography.Paragraph>
    </Modal>
  );
}
