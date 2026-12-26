import { useCallback, useEffect, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { Button, Modal, Result, Space, Typography } from 'antd';
import { useLocation, useNavigate } from 'react-router-dom';
import { session } from '../api/client';
import { trackLoginPrompted, type LoginTrigger } from '../lib/telemetry';
import { authHref } from './redirect';
import { LoginPromptContext } from './useSession';

export const LOGIN_PROMPT_TEXT = '完整功能请登录';

function useBack(): string {
  const loc = useLocation();
  return `${loc.pathname}${loc.search}`;
}

/**
 * Holds the login prompt modal. Opened by `useLoginPrompt()` (a guest clicked a write button or a login-only
 * link) and by the API client when the server answers 401 `LOGIN_REQUIRED` (trigger `other`).
 * Must sit inside the router.
 */
export function LoginPromptProvider({ children }: { children: ReactNode }) {
  const [open, setOpen] = useState(false);
  const navigate = useNavigate();
  const back = useBack();

  // One prompt on screen = one login_prompted: several 401s from one action (parallel queries) do not inflate
  // the guest funnel (review finding 3).
  const openRef = useRef(false);
  const prompt = useCallback((trigger: LoginTrigger) => {
    if (openRef.current) return;
    openRef.current = true;
    trackLoginPrompted(trigger);
    setOpen(true);
  }, []);
  const close = () => {
    openRef.current = false;
    setOpen(false);
  };

  useEffect(
    () =>
      session.onEvent((e) => {
        if (e.type === 'login-required') prompt('other');
      }),
    [prompt],
  );

  const go = (page: 'login' | 'register') => {
    close();
    navigate(authHref(page, back));
  };

  return (
    <LoginPromptContext.Provider value={prompt}>
      {children}
      <Modal
        open={open}
        title={LOGIN_PROMPT_TEXT}
        onCancel={close}
        footer={
          <Space>
            <Button onClick={() => go('register')}>注册</Button>
            <Button type="primary" onClick={() => go('login')}>
              登录
            </Button>
          </Space>
        }
      >
        <Typography.Paragraph>
          访客可以浏览热点、悬赏广场、说法详情和搜索。投票、评论、提交证据、发布和接悬赏需要先登录。
        </Typography.Paragraph>
      </Modal>
    </LoginPromptContext.Provider>
  );
}

/** Page body shown to a guest who opened a login-only page by URL. Records `login_prompted` once. */
export function LoginGate({ trigger }: { trigger: LoginTrigger }) {
  const back = useBack();
  const navigate = useNavigate();
  const sent = useRef(false);
  useEffect(() => {
    if (sent.current) return;
    sent.current = true;
    trackLoginPrompted(trigger);
  }, [trigger]);
  return (
    <Result
      status="info"
      title={LOGIN_PROMPT_TEXT}
      subTitle="这个页面需要登录后才能查看。"
      extra={
        <Space>
          <Button type="primary" onClick={() => navigate(authHref('login', back))}>
            登录
          </Button>
          <Button onClick={() => navigate(authHref('register', back))}>注册</Button>
        </Space>
      }
    />
  );
}
