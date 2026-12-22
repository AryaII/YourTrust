import { Alert, Button } from 'antd';
import { errorText } from '../api/errors';
import { asUiError } from '../api/query';

/** A failed read: the server message (or the fallback by ErrorCode) and a retry button. */
export function QueryError({ error, onRetry }: { error: unknown; onRetry?: () => void }) {
  return (
    <Alert
      type="error"
      showIcon
      data-testid="query-error"
      message={errorText(asUiError(error))}
      action={
        onRetry ? (
          <Button size="small" onClick={onRetry}>
            重试
          </Button>
        ) : undefined
      }
    />
  );
}
