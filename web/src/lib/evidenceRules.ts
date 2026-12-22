import { charLength } from './claimRules';
import { MAX_URL_LENGTH } from './urlInput';

/** Spec 13.2 证据说明: 1 to 1000 characters, plain text. */
export const EVIDENCE_BODY_MAX = 1000;
/** Spec 13.2 评论: 1 to 500 characters, plain text. */
export const COMMENT_BODY_MAX = 500;
/** Spec 13.2 证据来源: at most 5 materials, each at most 10 MB, image or PDF (`PresignRequest`). */
export const MATERIAL_MAX_COUNT = 5;
export const MATERIAL_MAX_BYTES = 10 * 1024 * 1024;
export const MATERIAL_MIMES = ['image/jpeg', 'image/png', 'image/webp', 'application/pdf'] as const;
export type MaterialMime = (typeof MATERIAL_MIMES)[number];
/** `PresignRequest.filename` is at most 200 characters. */
export const FILENAME_MAX = 200;

export const SOURCE_REQUIRED_MESSAGE = '请填写来源链接或上传材料';
export const SOURCE_SCHEME_MESSAGE = '来源链接必须以 http:// 或 https:// 开头';

/** Spec 13.2 证据说明: required after trimming, at most 1000 characters. */
export function evidenceBodyError(raw: string | undefined): string | null {
  const t = (raw ?? '').trim();
  if (!t) return '请填写证据说明';
  if (charLength(t) > EVIDENCE_BODY_MAX) return `证据说明最长 ${EVIDENCE_BODY_MAX} 个字`;
  return null;
}

/** Spec 13.2 评论: required after trimming, at most 500 characters. */
export function commentBodyError(raw: string | undefined): string | null {
  const t = (raw ?? '').trim();
  if (!t) return '请填写评论内容';
  if (charLength(t) > COMMENT_BODY_MAX) return `评论最长 ${COMMENT_BODY_MAX} 个字`;
  return null;
}

/**
 * The source link as `CreateEvidenceRequest.source_url` takes it (`pattern: ^https?://`, at most 2048), or null
 * when the field is empty. The scheme is matched case-insensitively and sent in lower case, since the contract's
 * pattern is case-sensitive and a scheme is not.
 */
export function sourceUrlValue(raw: string | undefined): string | null {
  const t = (raw ?? '').trim();
  if (!t) return null;
  const m = /^(https?):\/\//i.exec(t);
  return m ? `${m[1]!.toLowerCase()}${t.slice(m[1]!.length)}` : t;
}

/**
 * E31 (FR-CL-5): a link that is not http(s) is refused, and so is evidence with neither a link nor a material.
 * The link is checked for its form only; it is never fetched (E32).
 */
export function evidenceSourceError(raw: string | undefined, materialCount: number): string | null {
  const url = sourceUrlValue(raw);
  if (url === null) return materialCount > 0 ? null : SOURCE_REQUIRED_MESSAGE;
  if (!/^https?:\/\//.test(url)) return SOURCE_SCHEME_MESSAGE;
  if (url.length > MAX_URL_LENGTH) return `来源链接最长 ${MAX_URL_LENGTH} 个字符`;
  try {
    if (!new URL(url).hostname) return SOURCE_SCHEME_MESSAGE;
  } catch {
    return '来源链接格式不正确';
  }
  return null;
}

/** One chosen file: image (JPEG, PNG, WebP) or PDF, 1 byte to 10 MB. */
export function materialFileError(file: { type: string; size: number }): string | null {
  if (!(MATERIAL_MIMES as readonly string[]).includes(file.type)) return '只能上传 JPG、PNG、WebP 图片或 PDF';
  if (file.size <= 0) return '文件是空的';
  if (file.size > MATERIAL_MAX_BYTES) return '每个文件不能超过 10 MB';
  return null;
}
