/**
 * Register field rules, spec 13.3 and `RegisterRequest` in api/openapi.yaml. Checked next to the field before
 * anything is sent (E39 「在字段旁提示，不提交」). The server checks again; its answer wins.
 * Each function returns the error text, or null when the value is fine.
 */

/** 2 to 20 characters: Chinese, letters, digits, underscore; no spaces. */
const NICKNAME = /^[\p{Script=Han}A-Za-z0-9_]{2,20}$/u;
/** 11-digit mainland mobile number, same pattern as the contract. */
const PHONE = /^1[0-9]{10}$/;
/** Pragmatic shape check; the server has the authoritative one. */
const EMAIL = /^[^\s@]+@[^\s@]+\.[^\s@]+$/;

export function nicknameError(v: string): string | null {
  if (!v) return '请输入昵称';
  if (/\s/.test(v)) return '昵称不能包含空格';
  if (!NICKNAME.test(v)) return '昵称为 2 到 20 个字，只能用中英文、数字和下划线';
  return null;
}

export function emailError(v: string): string | null {
  if (!v) return null;
  if (v.length > 254) return '邮箱最长 254 个字符';
  if (!EMAIL.test(v)) return '邮箱格式不正确';
  return null;
}

export function phoneError(v: string): string | null {
  if (!v) return null;
  if (!PHONE.test(v)) return '请输入 11 位大陆手机号';
  return null;
}

export function passwordError(v: string): string | null {
  if (!v) return '请输入密码';
  if (v.length < 8 || v.length > 64) return '密码为 8 到 64 个字符';
  if (!/[A-Za-z]/.test(v) || !/[0-9]/.test(v)) return '密码须同时包含字母和数字';
  return null;
}

/** Email and phone: at least one. */
export function contactError(email: string, phone: string): string | null {
  return !email && !phone ? '邮箱和手机号至少填写一个' : null;
}
