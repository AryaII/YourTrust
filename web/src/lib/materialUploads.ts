import type { FormInstance, UploadFile } from 'antd';
import { useRef, useState } from 'react';
import { asUiError } from '../api/query';
import { UPLOAD_FAILED_MESSAGE, uploadMaterial, type UploadPurpose } from './upload';

export const UPLOAD_BLOCKED_MESSAGE = '有材料上传失败，请重试或移除';
export const UPLOAD_RUNNING_MESSAGE = '材料正在上传，请稍候';

/** A form field name: `material_keys`, or `['evidence', 2, 'material_keys']` inside a Form.List. */
export type FieldName = string | (string | number)[];

/**
 * Why a material list cannot be sent yet, or null. A file whose upload failed is never part of a request: the
 * form refuses to submit until it is uploaded again (重试) or removed (移除).
 */
export function materialListError(list: UploadFile[] | undefined): string | null {
  const l = list ?? [];
  if (l.some((f) => f.status === 'uploading')) return UPLOAD_RUNNING_MESSAGE;
  if (l.some((f) => f.status === 'error')) return UPLOAD_BLOCKED_MESSAGE;
  return null;
}

/**
 * Upload state of the materials of one form. The state of each file lives on the `UploadFile` in the form value:
 * `error` (its message in `response`), `uploading`, `done`; so the field rule ({@link materialListError}) and the
 * list rendering read the same thing. The `object_key` of an uploaded file is kept by `uid`, so a retry of the
 * submit does not upload it again. `purpose` goes to `presignUpload` (CI-B-030 (5)): certification materials get
 * keys that only `createCertification` accepts.
 */
export function useMaterialUploads(form: FormInstance, purpose: UploadPurpose = 'evidence') {
  const keys = useRef(new Map<string, string>());
  const [retrying, setRetrying] = useState(0);

  const patch = (name: FieldName, uid: string, p: Partial<UploadFile>) => {
    const list = (form.getFieldValue(name) as UploadFile[] | undefined) ?? [];
    form.setFieldValue(
      name,
      list.map((f) => (f.uid === uid ? { ...f, ...p } : f)),
    );
  };

  const uploadOne = async (name: FieldName, f: UploadFile): Promise<string | null> => {
    try {
      const key = await uploadMaterial(f.originFileObj as File, purpose);
      keys.current.set(f.uid, key);
      patch(name, f.uid, { status: 'done', response: undefined });
      return key;
    } catch (e) {
      patch(name, f.uid, { status: 'error', response: asUiError(e).message || UPLOAD_FAILED_MESSAGE });
      return null;
    }
  };

  return {
    /**
     * The `object_key`s of `list`, uploading the files not uploaded yet, in order. On the first failure that
     * file is marked failed, its message goes next to the field, and null is returned: nothing may be sent.
     */
    keysFor: async (name: FieldName, list: UploadFile[]): Promise<string[] | null> => {
      const out: string[] = [];
      for (const f of list) {
        const key = keys.current.get(f.uid) ?? (await uploadOne(name, f));
        if (key === null) {
          const failed = (form.getFieldValue(name) as UploadFile[] | undefined)?.find((x) => x.uid === f.uid);
          form.setFields([{ name, errors: [String(failed?.response ?? UPLOAD_FAILED_MESSAGE)] }]);
          return null;
        }
        out.push(key);
      }
      return out;
    },
    /** 重试: uploads one failed file again, then checks the field again (its error clears when none is left). */
    retry: async (name: FieldName, uid: string) => {
      const f = ((form.getFieldValue(name) as UploadFile[] | undefined) ?? []).find((x) => x.uid === uid);
      if (!f || f.status === 'uploading') return;
      keys.current.delete(uid);
      setRetrying((n) => n + 1);
      try {
        patch(name, uid, { status: 'uploading', response: undefined });
        await uploadOne(name, f);
        form.validateFields([name]).catch(() => undefined);
      } finally {
        setRetrying((n) => n - 1);
      }
    },
    /**
     * True while a 重试 runs. The form keeps its list shape (no item added or removed) until it ends: a retry
     * writes its result back to the field `name` it started on.
     */
    retrying: retrying > 0,
    /**
     * The server refused the materials of `name` (400 on `material_keys`: invalid, expired or already used):
     * their keys are forgotten and every file is marked failed with the server's message, so each is uploaded
     * again or removed before the next submit.
     */
    refuse: (name: FieldName, message: string) => {
      const list = (form.getFieldValue(name) as UploadFile[] | undefined) ?? [];
      for (const f of list) keys.current.delete(f.uid);
      form.setFieldValue(
        name,
        list.map((f) => ({ ...f, status: 'error' as const, response: message })),
      );
      form.setFields([{ name, errors: [message] }]);
    },
    clear: () => keys.current.clear(),
  };
}
