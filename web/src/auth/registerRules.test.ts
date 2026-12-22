import { describe, expect, it } from 'vitest';
import { contactError, emailError, nicknameError, passwordError, phoneError } from './registerRules';
import { authHref, safeRedirect } from './redirect';

describe('FR-AC-1 E39 register field rules (spec 13.3)', () => {
  it('nickname: 2 to 20 characters of Chinese, letters, digits, underscore; no spaces', () => {
    expect(nicknameError('小明')).toBeNull();
    expect(nicknameError('fact_checker_2026')).toBeNull();
    expect(nicknameError('一二三四五六七八九十一二三四五六七八九十')).toBeNull(); // 20
    expect(nicknameError('一二三四五六七八九十一二三四五六七八九十一')).not.toBeNull(); // 21
    expect(nicknameError('a')).not.toBeNull();
    expect(nicknameError('小 明')).toBe('昵称不能包含空格');
    expect(nicknameError('bad-name')).not.toBeNull();
    expect(nicknameError('')).toBe('请输入昵称');
  });

  it('email: optional, at most 254 characters, shaped like an address', () => {
    expect(emailError('')).toBeNull();
    expect(emailError('a@example.com')).toBeNull();
    expect(emailError('not-an-email')).toBe('邮箱格式不正确');
    expect(emailError(`${'a'.repeat(250)}@b.cn`)).toBe('邮箱最长 254 个字符');
  });

  it('phone: optional, 11-digit mainland number', () => {
    expect(phoneError('')).toBeNull();
    expect(phoneError('13800138000')).toBeNull();
    expect(phoneError('23800138000')).not.toBeNull();
    expect(phoneError('1380013800')).not.toBeNull();
  });

  it('email or phone: at least one', () => {
    expect(contactError('', '')).toBe('邮箱和手机号至少填写一个');
    expect(contactError('a@b.cn', '')).toBeNull();
    expect(contactError('', '13800138000')).toBeNull();
  });

  it('password: 8 to 64 characters with a letter and a digit', () => {
    expect(passwordError('abcd1234')).toBeNull(); // gitleaks:allow
    expect(passwordError('abc123')).toBe('密码为 8 到 64 个字符'); // gitleaks:allow
    expect(passwordError('a1'.repeat(33))).toBe('密码为 8 到 64 个字符');
    expect(passwordError('abcdefgh')).toBe('密码须同时包含字母和数字');
    expect(passwordError('12345678')).toBe('密码须同时包含字母和数字');
  });
});

describe('FR-AC-1 redirect after login (spec 13.3)', () => {
  it('accepts same-site paths only', () => {
    expect(safeRedirect('/claims/01HZ8K3M5Q7R9T1V3X5Z7B9D2F?tab=evidence')).toBe(
      '/claims/01HZ8K3M5Q7R9T1V3X5Z7B9D2F?tab=evidence',
    );
    for (const bad of [
      null,
      '',
      'https://evil.example',
      '//evil.example',
      '/\\evil.example',
      'javascript:x',
      '/a\nb',
    ]) {
      expect(safeRedirect(bad)).toBe('/');
    }
  });

  it('never loops back to the login or register page', () => {
    expect(safeRedirect('/login?redirect=/wallet')).toBe('/');
    expect(safeRedirect('/register')).toBe('/');
  });

  it('builds the login link with the current page', () => {
    expect(authHref('login', '/wallet')).toBe('/login?redirect=%2Fwallet');
    expect(authHref('register', '/')).toBe('/register');
  });
});
