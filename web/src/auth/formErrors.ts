import type { FormInstance } from 'antd';
import { errorText, type UiError } from '../api/errors';

/**
 * Puts field-level server errors next to their fields (E37, E38, E39) and returns the text for the form-level
 * alert: `null` when every error found its field.
 */
export function applyFieldErrors(form: FormInstance, e: UiError, fields: readonly string[]): string | null {
  const mine = e.fields.filter((f) => fields.includes(f.field));
  const rest = e.fields.filter((f) => !fields.includes(f.field));
  if (mine.length > 0) {
    form.setFields(mine.map((f) => ({ name: f.field, errors: [f.message] })));
  }
  if (rest.length > 0) return rest.map((f) => f.message).join('；');
  if (mine.length > 0) return null;
  return errorText(e);
}
