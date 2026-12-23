import { describe, expect, it } from 'vitest';
import { errorText, NETWORK_MESSAGE, toUiError } from './errors';

const res = (status: number, headers: Record<string, string> = {}) => new Response(null, { status, headers });
const body = (code: string, message: string, details?: unknown) => ({
  code,
  message,
  request_id: 'r1',
  details,
});

describe('FR-AC-1 error display by ErrorCode', () => {
  it('E37 EMAIL_TAKEN and PHONE_TAKEN belong to their fields', () => {
    expect(toUiError(body('EMAIL_TAKEN', '该邮箱已注册'), res(409)).fields).toEqual([
      { field: 'email', message: '该邮箱已注册' },
    ]);
    expect(toUiError(body('PHONE_TAKEN', '该手机号已注册'), res(409)).fields).toEqual([
      { field: 'phone', message: '该手机号已注册' },
    ]);
  });

  it('E38 NICKNAME_TAKEN belongs to the nickname field', () => {
    expect(toUiError(body('NICKNAME_TAKEN', '昵称已被使用'), res(409)).fields[0]?.field).toBe('nickname');
  });

  it('E39 VALIDATION_FAILED details.fields become field errors; malformed entries are ignored', () => {
    const e = toUiError(
      body('VALIDATION_FAILED', '参数不合法', {
        fields: [{ field: 'password', rule: 'pattern', message: '密码须含字母和数字' }, { nope: 1 }, 'x'],
      }),
      res(400),
    );
    expect(e.code).toBe('VALIDATION_FAILED');
    expect(e.fields).toEqual([{ field: 'password', message: '密码须含字母和数字' }]);
  });

  it('E40 LOGIN_LOCKED shows the wait time from Retry-After', () => {
    const e = toUiError(
      body('LOGIN_LOCKED', '登录失败次数过多，请 15 分钟后再试'),
      res(429, { 'Retry-After': '900' }),
    );
    expect(e.retryAfter).toBe(900);
    expect(errorText(e)).toContain('15 分钟');
  });

  it('E57 Retry-After on 503: 0 is kept, a missing or unreadable header is undefined', () => {
    const ai = body('AI_UNAVAILABLE', 'AI 暂时不可用');
    expect(toUiError(ai, res(503, { 'Retry-After': '10' })).retryAfter).toBe(10);
    expect(toUiError(ai, res(503, { 'Retry-After': '0' })).retryAfter).toBe(0);
    expect(toUiError(ai, res(503)).retryAfter).toBeUndefined();
    expect(toUiError(ai, res(503, { 'Retry-After': 'soon' })).retryAfter).toBeUndefined();
    expect(toUiError(ai, res(503, { 'Retry-After': '-1' })).retryAfter).toBeUndefined();
    // 0 on a 429 shows the message without a wait time.
    expect(errorText(toUiError(body('RATE_LIMITED', '请求过于频繁'), res(429, { 'Retry-After': '0' })))).toBe(
      '请求过于频繁',
    );
  });

  it('E41 ACCOUNT_BANNED keeps the server text', () => {
    const e = toUiError(body('ACCOUNT_BANNED', '账号已被封禁'), res(403));
    expect(e.code).toBe('ACCOUNT_BANNED');
    expect(errorText(e)).toBe('账号已被封禁');
  });

  it('falls back to a Chinese text when the body is not the standard shape', () => {
    expect(toUiError('<html>bad gateway</html>', res(502)).message).toBe('服务器出错了，请稍后再试');
    expect(toUiError(undefined, res(503)).message).toBe('服务暂时不可用，请稍后再试');
    expect(toUiError(undefined, undefined).message).toBe(NETWORK_MESSAGE);
  });

  it('an unknown code is UNKNOWN but still shows the server message', () => {
    const e = toUiError(body('SOMETHING_NEW', '新的错误'), res(409));
    expect(e.code).toBe('UNKNOWN');
    expect(e.message).toBe('新的错误');
    expect(e.fields).toEqual([]);
  });
});
