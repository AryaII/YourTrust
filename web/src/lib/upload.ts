import { api } from '../api/client';
import { networkError, toUiError, type UiError } from '../api/errors';
import { firstChars } from './claimRules';
import { FILENAME_MAX, type MaterialMime } from './evidenceRules';
import { safeHref } from './urlInput';

export const UPLOAD_FAILED_MESSAGE = '材料上传失败，请重试';

function uploadFailed(): UiError {
  return { code: 'UNKNOWN', message: UPLOAD_FAILED_MESSAGE, fields: [] };
}

/**
 * Uploads one evidence material (FR-CL-5): `presignUpload`, then a PUT of the file to the signed URL with exactly
 * the headers the server signed. The PUT goes straight to the object store with the plain `fetch`: it never
 * carries the user's bearer token. Returns the `object_key` for `material_keys`; throws a `UiError`.
 */
export async function uploadMaterial(file: File): Promise<string> {
  let presigned;
  try {
    presigned = await api.POST('/api/v1/uploads/presign', {
      body: {
        filename: firstChars(file.name, FILENAME_MAX) || 'material',
        mime: file.type as MaterialMime,
        size_bytes: file.size,
      },
    });
  } catch {
    throw networkError();
  }
  const { data, error, response } = presigned;
  if (!data) throw toUiError(error, response);
  const href = safeHref(data.upload_url);
  if (!href) throw uploadFailed();
  let put: Response;
  try {
    put = await fetch(new Request(href, { method: data.method, headers: data.headers, body: file }));
  } catch {
    throw uploadFailed();
  }
  if (!put.ok) throw uploadFailed();
  return data.object_key;
}
